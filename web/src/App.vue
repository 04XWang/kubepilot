<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  Activity,
  CheckCircle2,
  ClipboardList,
  Download,
  FileText,
  HardDrive,
  Layers,
  Play,
  Plus,
  RefreshCw,
  Rocket,
  Server,
  Settings,
  ShieldCheck,
  Terminal,
  Trash2,
  TriangleAlert,
  X
} from 'lucide-vue-next'

// 后端支持的所有操作。这里和 server/main.go 里的 operations 列表保持一致，
// 这样新增按钮时 TypeScript 会提醒我们补图标和提交逻辑。
type OperationId =
  | 'download'
  | 'render'
  | 'syntax'
  | 'ping'
  | 'facts'
  | 'deploy'
  | 'fdisk'
  | 'certificates'
  | 'healthcheck'
  | 'reset'

interface DeployConfig {
  profileName: string
  deploymentMode: 'single' | 'cluster'
  downloadArch: 'amd64' | 'arm64'
  allowMasterSchedule: boolean
  useExternalLB: boolean
  skipHostKeyChecking: boolean
  system: {
    timezone: string
    allowPasswordAuthentication: boolean
    firewalldEnabled: boolean
    selinuxEnabled: boolean
    ntpEnabled: boolean
    sshKeyPath: string
  }
  loadBalancer: {
    enabled: boolean
    ip: string
    domainName: string
    port: number
  }
  versions: Record<string, string>
  kubernetes: {
    ipv4Stack: boolean
    ipv6Stack: boolean
    podsSubnet: string
    podsSubnetIPv6: string
    serviceAddresses: string
    serviceAddressesIPv6: string
    serviceNodePortRange: string
    nodePrefix: number
    nodePrefixIPv6: number
    kubeProxyMode: string
    kubeProxyReplacement: boolean
    strictARP: boolean
  }
  containerd: {
    sandboxImageRepo: string
    sandboxImageTag: string
    registryMirror: string
  }
  networkPlugin: 'calico' | 'flannel' | 'cilium' | 'none'
  network: {
    calicoMode: string
    flannelMode: string
    calicoRegistry: string
    ciliumRegistry: string
    flannelRegistry: string
    appsRegistry: string
  }
  addons: {
    helm: boolean
    coreDNS: boolean
    nodeLocalDNS: boolean
    metricsServer: boolean
    nodeProblemDetector: boolean
    nvidiaDevicePlugin: boolean
  }
  nodes: {
    single: NodeItem
    etcd: NodeItem[]
    master: NodeItem[]
    worker: NodeItem[]
    haproxy: HaproxyNode[]
  }
  disk: {
    disk: string
    dir: string
    partitionNum: string
    limit: string
    flushIPTables: boolean
  }
  run: {
    limit: string
    tags: string
    skipTags: string
    check: boolean
    verbosity: string
  }
}

interface NodeItem {
  ip: string
  hostname: string
  gpu: boolean
}

interface HaproxyNode {
  ip: string
  hostname: string
  type: string
  priority: number
}

interface Artifact {
  name: string
  url: string
  relPath: string
  required: boolean
}

interface RenderResponse {
  inventory: string
  allYAML: string
  packages: Artifact[]
  imagesYAML: string
  commands: string[]
}

interface Job {
  id: string
  operation: OperationId
  status: string
  startedAt: string
  finishedAt?: string
  command?: string[]
  workDir?: string
  logPath: string
  error?: string
}

interface SystemStatus {
  hostname: string
  os: string
  arch: string
  cpuCores: number
  memoryTotalMB: number
  diskTotalGB: number
  diskFreeGB: number
  tools: Record<string, string>
}

// 页面状态集中放在顶层，便于看清楚这个控制台的数据流：
// 1. defaults 拉取默认配置；
// 2. 表单变化后自动 render；
// 3. 提交 job 后轮询日志。
const config = ref<DeployConfig | null>(null)
const renderData = ref<RenderResponse | null>(null)
const activePreview = ref<'inventory' | 'allYAML' | 'packages' | 'images' | 'commands'>('inventory')
const operation = ref<OperationId>('download')
const operations = ref<{ id: OperationId; name: string }[]>([])
const systemStatus = ref<SystemStatus | null>(null)
const jobs = ref<Job[]>([])
const activeJob = ref<Job | null>(null)
const jobLog = ref('')
const loading = ref(true)
const busy = ref(false)
const apiError = ref('')
const confirmText = ref('')
const apiRoot = ''
let renderTimer = 0
let pollTimer = 0

const dangerousConfirm = computed(() => {
  if (operation.value === 'fdisk') return 'FORMAT'
  if (operation.value === 'reset') return 'RESET'
  return ''
})

const selectedOperation = computed(() => operations.value.find((item) => item.id === operation.value))

const previewText = computed(() => {
  if (!renderData.value) return ''
  if (activePreview.value === 'inventory') return renderData.value.inventory
  if (activePreview.value === 'allYAML') return renderData.value.allYAML
  if (activePreview.value === 'images') return renderData.value.imagesYAML
  if (activePreview.value === 'commands') return renderData.value.commands.join('\n')
  return JSON.stringify(renderData.value.packages, null, 2)
})

const packageCount = computed(() => renderData.value?.packages.length ?? 0)

onMounted(refreshAll)

// 页面级刷新会同时更新配置预览、控制节点环境和任务列表。
// 空服务器刚安装完依赖时，点一次刷新即可重新识别 Go/Node/Ansible 等工具。
async function refreshAll() {
  await loadDefaults()
  await loadSystemStatus()
  await refreshJobs()
}

// 配置变化时做防抖预览，避免每输入一个字符就请求一次后端。
watch(config, () => {
  if (!config.value) return
  window.clearTimeout(renderTimer)
  renderTimer = window.setTimeout(() => renderPreview(), 500)
}, { deep: true })

// API 封装只处理 JSON 和错误文本，业务逻辑留在调用处，方便以后替换鉴权或路径前缀。
async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(`${apiRoot}${path}`, {
    headers: { 'Content-Type': 'application/json' },
    ...init
  })
  if (!response.ok) {
    const body = await response.json().catch(() => ({ error: response.statusText }))
    throw new Error(body.error || response.statusText)
  }
  return response.json() as Promise<T>
}

// 后端默认值来自已归档 Ansible 配置，页面初始值不要在前端硬编码两份。
async function loadDefaults() {
  loading.value = true
  apiError.value = ''
  try {
    const data = await api<{ config: DeployConfig; operations: { id: OperationId; name: string }[] }>('/api/defaults')
    config.value = data.config
    operations.value = data.operations
    await renderPreview()
  } catch (err) {
    apiError.value = err instanceof Error ? err.message : String(err)
  } finally {
    loading.value = false
  }
}

// 控制节点状态来自当前运行 Web 后端的服务器，用来辅助空服务器首装判断依赖是否齐全。
async function loadSystemStatus() {
  systemStatus.value = await api<SystemStatus>('/api/system').catch(() => null)
}

// 预览是“执行前的事实来源”：用户看到的 inventory/all.yml 就是任务工作目录会写入的内容。
async function renderPreview() {
  if (!config.value) return
  apiError.value = ''
  try {
    renderData.value = await api<RenderResponse>('/api/render', {
      method: 'POST',
      body: JSON.stringify(config.value)
    })
  } catch (err) {
    apiError.value = err instanceof Error ? err.message : String(err)
  }
}

async function refreshJobs() {
  jobs.value = await api<Job[]>('/api/jobs').catch(() => [])
}

// 所有操作都通过统一 job 接口提交；危险操作只靠 confirmText 放行，不在前端拼 shell 命令。
async function startJob() {
  if (!config.value || busy.value) return
  apiError.value = ''
  busy.value = true
  try {
    const job = await api<Job>('/api/jobs', {
      method: 'POST',
      body: JSON.stringify({ operation: operation.value, confirm: confirmText.value, config: config.value })
    })
    activeJob.value = job
    confirmText.value = ''
    await refreshJobs()
    pollJob(job.id)
  } catch (err) {
    apiError.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

// 任务日志轮询保持简单：任务结束后停止轮询并刷新历史列表。
function pollJob(id: string) {
  window.clearInterval(pollTimer)
  const tick = async () => {
    const job = await api<Job>(`/api/jobs/${id}`).catch(() => null)
    if (job) activeJob.value = job
    const log = await fetch(`${apiRoot}/api/jobs/${id}/log`).then((res) => res.text()).catch(() => '')
    jobLog.value = log
    if (job && ['succeeded', 'failed'].includes(job.status)) {
      window.clearInterval(pollTimer)
      await refreshJobs()
    }
  }
  tick()
  pollTimer = window.setInterval(tick, 2000)
}

// 切换单节点/集群时同步几个强关联默认项，减少用户重复勾选。
function setMode(mode: 'single' | 'cluster') {
  if (!config.value) return
  config.value.deploymentMode = mode
  config.value.loadBalancer.enabled = mode === 'cluster'
  config.value.allowMasterSchedule = mode === 'single'
}

function addNode(group: 'etcd' | 'master' | 'worker') {
  if (!config.value) return
  const next = config.value.nodes[group].length + 1
  config.value.nodes[group].push({ ip: `10.44.105.${100 + next}`, hostname: `${group}-${String(next).padStart(3, '0')}`, gpu: false })
}

function removeNode(group: 'etcd' | 'master' | 'worker', index: number) {
  config.value?.nodes[group].splice(index, 1)
}

function addHaproxy() {
  if (!config.value) return
  const next = config.value.nodes.haproxy.length + 1
  config.value.nodes.haproxy.push({ ip: `10.43.75.${196 + next}`, hostname: `haproxy-${String(next).padStart(3, '0')}`, type: next === 1 ? 'MASTER' : 'BACKUP', priority: Math.max(50, 110 - next * 10) })
}

function removeHaproxy(index: number) {
  config.value?.nodes.haproxy.splice(index, 1)
}

function statusText(status: string) {
  const map: Record<string, string> = {
    running: '运行中',
    succeeded: '成功',
    failed: '失败'
  }
  return map[status] || status
}

function operationIcon(id: OperationId) {
  return {
    download: Download,
    render: FileText,
    syntax: ClipboardList,
    ping: Activity,
    facts: Server,
    deploy: Rocket,
    fdisk: HardDrive,
    certificates: ShieldCheck,
    healthcheck: Activity,
    reset: Trash2
  }[id]
}

function toolOk(name: string) {
  return !!systemStatus.value?.tools[name]
}

function toolTitle(name: string) {
  return systemStatus.value?.tools[name] || `未检测到 ${name}`
}
</script>

<template>
  <div class="app-shell">
    <header class="topbar">
      <div>
        <div class="brandline">
          <Server :size="22" />
          <h1>KubePilot</h1>
        </div>
      </div>
      <button class="icon-button" title="刷新" @click="refreshAll">
        <RefreshCw :size="18" />
      </button>
    </header>

    <aside class="sidebar">
      <section class="rail-section">
        <label class="label">部署模式</label>
        <div class="segmented">
          <button :class="{ active: config?.deploymentMode === 'single' }" @click="setMode('single')">单节点</button>
          <button :class="{ active: config?.deploymentMode === 'cluster' }" @click="setMode('cluster')">集群</button>
        </div>
      </section>

      <section class="rail-section">
        <label class="label">操作</label>
        <div class="operation-list">
          <button
            v-for="item in operations"
            :key="item.id"
            :class="{ active: operation === item.id }"
            @click="operation = item.id"
          >
            <component :is="operationIcon(item.id)" :size="17" />
            <span>{{ item.name }}</span>
          </button>
        </div>
      </section>

      <section v-if="dangerousConfirm" class="rail-section danger-box">
        <label class="label">确认</label>
        <input v-model="confirmText" :placeholder="dangerousConfirm" />
      </section>

      <button class="primary-action" :disabled="busy || !config || (!!dangerousConfirm && confirmText !== dangerousConfirm)" @click="startJob">
        <Play :size="18" />
        <span>{{ busy ? '提交中' : selectedOperation?.name || '执行' }}</span>
      </button>

      <section class="rail-section">
        <label class="label">最近任务</label>
        <div class="job-list">
          <button v-for="job in jobs.slice(0, 6)" :key="job.id" @click="activeJob = job; pollJob(job.id)">
            <span>{{ statusText(job.status) }}</span>
            <small>{{ job.operation }}</small>
          </button>
        </div>
      </section>
    </aside>

    <main class="workspace">
      <div v-if="apiError" class="error-bar">{{ apiError }}</div>
      <div v-if="loading" class="loading">加载中</div>

      <template v-if="config">
      <section class="surface env-strip" v-if="systemStatus">
        <div class="env-main">
          <div class="section-title">
            <Terminal :size="18" />
            <h2>环境状态</h2>
          </div>
          <div class="env-facts">
            <span>{{ systemStatus.hostname }}</span>
            <span>{{ systemStatus.os }}</span>
            <span>{{ systemStatus.arch }}</span>
            <span>{{ systemStatus.cpuCores }}C</span>
            <span>{{ Math.round(systemStatus.memoryTotalMB / 1024) }}G</span>
            <span>磁盘 {{ systemStatus.diskFreeGB }}G / {{ systemStatus.diskTotalGB }}G</span>
          </div>
        </div>
        <div class="tool-state">
          <span :class="{ ok: toolOk('go') }" :title="toolTitle('go')"><component :is="toolOk('go') ? CheckCircle2 : TriangleAlert" :size="15" />Go</span>
          <span :class="{ ok: toolOk('node') }" :title="toolTitle('node')"><component :is="toolOk('node') ? CheckCircle2 : TriangleAlert" :size="15" />Node</span>
          <span :class="{ ok: toolOk('npm') }" :title="toolTitle('npm')"><component :is="toolOk('npm') ? CheckCircle2 : TriangleAlert" :size="15" />npm</span>
          <span :class="{ ok: toolOk('ansible') }" :title="toolTitle('ansible')"><component :is="toolOk('ansible') ? CheckCircle2 : TriangleAlert" :size="15" />Ansible</span>
        </div>
      </section>

      <section class="surface basics">
        <div class="section-title">
          <Settings :size="18" />
          <h2>基础配置</h2>
        </div>
        <div class="field-grid four">
          <label>
            <span>方案名</span>
            <input v-model="config.profileName" />
          </label>
          <label>
            <span>架构</span>
            <select v-model="config.downloadArch">
              <option value="amd64">amd64</option>
              <option value="arm64">arm64</option>
            </select>
          </label>
          <label>
            <span>时区</span>
            <input v-model="config.system.timezone" />
          </label>
          <label>
            <span>SSH 公钥</span>
            <input v-model="config.system.sshKeyPath" />
          </label>
        </div>
        <div class="toggle-row">
          <label><input type="checkbox" v-model="config.system.allowPasswordAuthentication" /> 允许密码登录</label>
          <label><input type="checkbox" v-model="config.system.firewalldEnabled" /> 启用 firewalld</label>
          <label><input type="checkbox" v-model="config.system.selinuxEnabled" /> 启用 SELinux/AppArmor</label>
          <label><input type="checkbox" v-model="config.system.ntpEnabled" /> 配置 NTP</label>
        </div>
      </section>

      <section class="surface">
        <div class="section-title">
          <Activity :size="18" />
          <h2>执行选项</h2>
        </div>
        <div class="field-grid four">
          <label>
            <span>限定节点</span>
            <input v-model="config.run.limit" placeholder="IP、worker 或 master" />
          </label>
          <label>
            <span>tags</span>
            <input v-model="config.run.tags" placeholder="containerd,worker" />
          </label>
          <label>
            <span>skip-tags</span>
            <input v-model="config.run.skipTags" placeholder="haproxy,keepalived" />
          </label>
          <label>
            <span>详细级别</span>
            <select v-model="config.run.verbosity">
              <option value="">默认</option>
              <option value="-v">-v</option>
              <option value="-vv">-vv</option>
              <option value="-vvv">-vvv</option>
              <option value="-vvvv">-vvvv</option>
            </select>
          </label>
        </div>
        <div class="toggle-row">
          <label><input type="checkbox" v-model="config.run.check" /> Ansible check mode</label>
        </div>
      </section>

      <section class="surface">
        <div class="section-title">
          <Layers :size="18" />
          <h2>版本与网络</h2>
        </div>
        <div class="field-grid five">
          <label><span>Kubernetes</span><input v-model="config.versions.kubernetes" /></label>
          <label><span>etcd</span><input v-model="config.versions.etcd" /></label>
          <label><span>containerd</span><input v-model="config.versions.containerd" /></label>
          <label><span>runc</span><input v-model="config.versions.runc" /></label>
          <label><span>crictl</span><input v-model="config.versions.criTools" /></label>
          <label><span>CNI Plugins</span><input v-model="config.versions.cniPlugins" /></label>
          <label><span>kube-proxy</span>
            <select v-model="config.kubernetes.kubeProxyMode">
              <option value="nftables">nftables</option>
              <option value="ipvs">ipvs</option>
              <option value="iptables">iptables</option>
            </select>
          </label>
          <label><span>Pod 网段</span><input v-model="config.kubernetes.podsSubnet" /></label>
          <label><span>Service 网段</span><input v-model="config.kubernetes.serviceAddresses" /></label>
          <label><span>NodePort</span><input v-model="config.kubernetes.serviceNodePortRange" /></label>
        </div>
        <div class="plugin-row">
          <label :class="{ active: config.networkPlugin === 'calico' }"><input type="radio" value="calico" v-model="config.networkPlugin" /> Calico</label>
          <label :class="{ active: config.networkPlugin === 'flannel' }"><input type="radio" value="flannel" v-model="config.networkPlugin" /> Flannel</label>
          <label :class="{ active: config.networkPlugin === 'cilium' }"><input type="radio" value="cilium" v-model="config.networkPlugin" /> Cilium</label>
          <label :class="{ active: config.networkPlugin === 'none' }"><input type="radio" value="none" v-model="config.networkPlugin" /> None</label>
        </div>
        <div class="field-grid four">
          <label><span>Calico 模式</span><select v-model="config.network.calicoMode"><option value="ipip">ipip</option><option value="bgp">bgp</option><option value="mix">mix</option></select></label>
          <label><span>Flannel 模式</span><select v-model="config.network.flannelMode"><option value="vxlan">vxlan</option><option value="host-gw">host-gw</option></select></label>
          <label><span>镜像仓库</span><input v-model="config.network.appsRegistry" /></label>
          <label><span>Pause 镜像</span><input v-model="config.containerd.sandboxImageRepo" /></label>
        </div>
        <div class="toggle-row">
          <label><input type="checkbox" v-model="config.kubernetes.ipv4Stack" /> IPv4</label>
          <label><input type="checkbox" v-model="config.kubernetes.ipv6Stack" /> IPv6</label>
          <label><input type="checkbox" v-model="config.kubernetes.kubeProxyReplacement" /> 替换 kube-proxy</label>
          <label><input type="checkbox" v-model="config.kubernetes.strictARP" /> strict ARP</label>
        </div>
      </section>

      <section class="surface">
        <div class="section-title">
          <ClipboardList :size="18" />
          <h2>组件</h2>
        </div>
        <div class="component-grid">
          <label><input type="checkbox" v-model="config.addons.helm" /> Helm</label>
          <label><input type="checkbox" v-model="config.addons.coreDNS" /> CoreDNS</label>
          <label><input type="checkbox" v-model="config.addons.nodeLocalDNS" /> NodeLocalDNS</label>
          <label><input type="checkbox" v-model="config.addons.metricsServer" /> metrics-server</label>
          <label><input type="checkbox" v-model="config.addons.nodeProblemDetector" /> node-problem-detector</label>
          <label><input type="checkbox" v-model="config.addons.nvidiaDevicePlugin" /> NVIDIA device plugin</label>
        </div>
      </section>

      <section class="surface" v-if="config.deploymentMode === 'single'">
        <div class="section-title">
          <Server :size="18" />
          <h2>单节点</h2>
        </div>
        <div class="node-line">
          <input v-model="config.nodes.single.ip" placeholder="IP" />
          <input v-model="config.nodes.single.hostname" placeholder="hostname" />
          <label><input type="checkbox" v-model="config.nodes.single.gpu" /> GPU</label>
          <label><input type="checkbox" v-model="config.allowMasterSchedule" /> master 可调度</label>
        </div>
      </section>

      <section class="surface" v-else>
        <div class="section-title">
          <Server :size="18" />
          <h2>集群节点</h2>
        </div>
        <div class="cluster-grid">
          <div class="node-table">
            <div class="table-title"><span>etcd</span><button title="添加 etcd" @click="addNode('etcd')"><Plus :size="16" /></button></div>
            <div v-for="(node, index) in config.nodes.etcd" :key="`etcd-${index}`" class="node-row">
              <input v-model="node.ip" />
              <input v-model="node.hostname" />
              <button title="删除" @click="removeNode('etcd', index)"><X :size="15" /></button>
            </div>
          </div>
          <div class="node-table">
            <div class="table-title"><span>master</span><button title="添加 master" @click="addNode('master')"><Plus :size="16" /></button></div>
            <div v-for="(node, index) in config.nodes.master" :key="`master-${index}`" class="node-row">
              <input v-model="node.ip" />
              <input v-model="node.hostname" />
              <button title="删除" @click="removeNode('master', index)"><X :size="15" /></button>
            </div>
          </div>
          <div class="node-table">
            <div class="table-title"><span>worker</span><button title="添加 worker" @click="addNode('worker')"><Plus :size="16" /></button></div>
            <div v-for="(node, index) in config.nodes.worker" :key="`worker-${index}`" class="node-row">
              <input v-model="node.ip" />
              <input v-model="node.hostname" />
              <label class="small-check"><input type="checkbox" v-model="node.gpu" /> GPU</label>
              <button title="删除" @click="removeNode('worker', index)"><X :size="15" /></button>
            </div>
          </div>
        </div>

        <div class="lb-bar">
          <label><input type="checkbox" v-model="config.loadBalancer.enabled" /> HAProxy + Keepalived</label>
          <label><input type="checkbox" v-model="config.useExternalLB" /> 外部负载均衡</label>
          <input v-model="config.loadBalancer.ip" placeholder="VIP" />
          <input type="number" v-model.number="config.loadBalancer.port" placeholder="端口" />
        </div>
        <div class="node-table haproxy-table" v-if="config.loadBalancer.enabled && !config.useExternalLB">
          <div class="table-title"><span>haproxy</span><button title="添加 haproxy" @click="addHaproxy"><Plus :size="16" /></button></div>
          <div v-for="(node, index) in config.nodes.haproxy" :key="`haproxy-${index}`" class="node-row haproxy-row">
            <input v-model="node.ip" />
            <input v-model="node.hostname" />
            <select v-model="node.type"><option value="MASTER">MASTER</option><option value="BACKUP">BACKUP</option></select>
            <input type="number" v-model.number="node.priority" />
            <button title="删除" @click="removeHaproxy(index)"><X :size="15" /></button>
          </div>
        </div>
      </section>

      <section class="surface">
        <div class="section-title">
          <HardDrive :size="18" />
          <h2>磁盘与范围</h2>
        </div>
        <div class="field-grid four">
          <label><span>磁盘</span><input v-model="config.disk.disk" /></label>
          <label><span>挂载目录</span><input v-model="config.disk.dir" /></label>
          <label><span>分区号</span><input v-model="config.disk.partitionNum" /></label>
          <label><span>-l 限定</span><input v-model="config.disk.limit" placeholder="10.44.105.121 或 worker" /></label>
        </div>
        <div class="toggle-row">
          <label><input type="checkbox" v-model="config.disk.flushIPTables" /> reset 清理 iptables</label>
        </div>
      </section>
      </template>

      <section v-else-if="!loading" class="surface empty-state">
        <div class="section-title">
          <Server :size="18" />
          <h2>等待后端</h2>
        </div>
        <p>启动 Go 后端后，这里会显示 Kubernetes 部署配置表单。</p>
      </section>
    </main>

    <aside class="preview">
      <section class="surface preview-surface">
        <div class="section-title">
          <FileText :size="18" />
          <h2>生成预览</h2>
          <button class="mini-button" title="刷新预览" @click="renderPreview"><RefreshCw :size="15" /></button>
        </div>
        <div class="tabs">
          <button :class="{ active: activePreview === 'inventory' }" @click="activePreview = 'inventory'">inventory</button>
          <button :class="{ active: activePreview === 'allYAML' }" @click="activePreview = 'allYAML'">all.yml</button>
          <button :class="{ active: activePreview === 'packages' }" @click="activePreview = 'packages'">包 {{ packageCount }}</button>
          <button :class="{ active: activePreview === 'images' }" @click="activePreview = 'images'">镜像</button>
          <button :class="{ active: activePreview === 'commands' }" @click="activePreview = 'commands'">命令</button>
        </div>
        <pre>{{ previewText }}</pre>
      </section>

      <section class="surface log-surface">
        <div class="section-title">
          <Activity :size="18" />
          <h2>任务日志</h2>
          <span v-if="activeJob" class="status-pill" :class="activeJob.status">{{ statusText(activeJob.status) }}</span>
        </div>
        <div v-if="activeJob" class="job-meta">
          <span>{{ activeJob.id }}</span>
          <span>{{ activeJob.operation }}</span>
        </div>
        <pre class="log">{{ jobLog || '暂无任务日志' }}</pre>
      </section>
    </aside>
  </div>
</template>
