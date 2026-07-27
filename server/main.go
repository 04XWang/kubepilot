package main

// KubePilot 后端。
//
// 这个程序刻意保持“薄封装”：
// - 已验证的 Ansible 脚本仍然保存在 ansible/ 目录；
// - Go 后端只负责接收 Web 表单、生成 inventory/group_vars、归档离线包、启动 Ansible；
// - 每次操作都复制一份临时 workspace 到 runtime/jobs/<job-id>/workspace，
//   这样任务执行过程不会污染 ansible/ 里的归档脚本。
//
// 后端只使用 Go 标准库，目的是减少在离线服务器上部署控制台本身的依赖。
import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Server struct {
	// root 是 KubePilot 根目录，后端会从这里定位 ansible/、archives/ 和 web/dist。
	root string
	// ansibleDir 存放已验证过的原始部署脚本副本。
	ansibleDir string
	// archiveDir 存放离线二进制包、镜像清单和下载 manifest。
	archiveDir string
	// runtimeDir 存放每次任务的工作副本和日志。
	runtimeDir string
	// jobs 只保留当前进程内任务索引；详细日志落盘，重启后仍可看文件。
	jobs map[string]*Job
	mu   sync.Mutex
}

// Job 是 Web 页面轮询的任务摘要。
// 真正的完整执行输出写在 LogPath 指向的 task.log 中。
type Job struct {
	ID         string    `json:"id"`
	Operation  string    `json:"operation"`
	Status     string    `json:"status"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	Command    []string  `json:"command,omitempty"`
	WorkDir    string    `json:"workDir,omitempty"`
	LogPath    string    `json:"logPath"`
	Error      string    `json:"error,omitempty"`
}

// JobRequest 是前端提交操作时的统一请求体。
// operation 决定执行下载、部署、健康检查还是重置等动作。
type JobRequest struct {
	Operation string       `json:"operation"`
	Confirm   string       `json:"confirm"`
	Config    DeployConfig `json:"config"`
}

// DeployConfig 是 Web 表单的完整配置模型。
// 字段命名尽量贴近 group_vars/all.yml 和 inventory，降低映射成本。
type DeployConfig struct {
	ProfileName         string         `json:"profileName"`
	DeploymentMode      string         `json:"deploymentMode"`
	DownloadArch        string         `json:"downloadArch"`
	AllowMasterSchedule bool           `json:"allowMasterSchedule"`
	UseExternalLB       bool           `json:"useExternalLB"`
	SkipHostKeyChecking bool           `json:"skipHostKeyChecking"`
	System              SystemConfig   `json:"system"`
	LoadBalancer        LoadBalancer   `json:"loadBalancer"`
	Versions            VersionConfig  `json:"versions"`
	Kubernetes          KubernetesNet  `json:"kubernetes"`
	Containerd          ContainerdCfg  `json:"containerd"`
	NetworkPlugin       string         `json:"networkPlugin"`
	Network             NetworkConfig  `json:"network"`
	Addons              AddonConfig    `json:"addons"`
	Nodes               NodeGroups     `json:"nodes"`
	Disk                DiskConfig     `json:"disk"`
	Run                 RunOptions     `json:"run"`
	ExtraVars           map[string]any `json:"extraVars,omitempty"`
}

// SystemConfig 只保留 K8s 初始化脚本确实会用到的系统级选项。
type SystemConfig struct {
	Timezone                    string `json:"timezone"`
	AllowPasswordAuthentication bool   `json:"allowPasswordAuthentication"`
	FirewalldEnabled            bool   `json:"firewalldEnabled"`
	SELinuxEnabled              bool   `json:"selinuxEnabled"`
	NTPEnabled                  bool   `json:"ntpEnabled"`
	SSHKeyPath                  string `json:"sshKeyPath"`
}

// LoadBalancer 描述 Kubernetes API Server 的高可用入口。
// 单节点模式默认跳过 haproxy/keepalived，集群模式可选择外部 LB。
type LoadBalancer struct {
	Enabled    bool   `json:"enabled"`
	IP         string `json:"ip"`
	DomainName string `json:"domainName"`
	Port       int    `json:"port"`
}

// VersionConfig 集中管理离线包和镜像所需版本。
// 这些版本会同时影响下载地址、group_vars/all.yml 和 images.yaml。
type VersionConfig struct {
	Kubernetes          string `json:"kubernetes"`
	Etcd                string `json:"etcd"`
	Containerd          string `json:"containerd"`
	Runc                string `json:"runc"`
	CNIPlugins          string `json:"cniPlugins"`
	CRITools            string `json:"criTools"`
	Helm                string `json:"helm"`
	Calico              string `json:"calico"`
	Cilium              string `json:"cilium"`
	Flannel             string `json:"flannel"`
	FlannelCNIPlugin    string `json:"flannelCNIPlugin"`
	CoreDNS             string `json:"coreDNS"`
	NodeLocalDNS        string `json:"nodeLocalDNS"`
	MetricsServer       string `json:"metricsServer"`
	NodeProblemDetector string `json:"nodeProblemDetector"`
	NvidiaDevicePlugin  string `json:"nvidiaDevicePlugin"`
}

// KubernetesNet 保存集群网络和 kube-proxy 相关配置。
type KubernetesNet struct {
	IPv4Stack            bool   `json:"ipv4Stack"`
	IPv6Stack            bool   `json:"ipv6Stack"`
	PodsSubnet           string `json:"podsSubnet"`
	PodsSubnetIPv6       string `json:"podsSubnetIPv6"`
	ServiceAddresses     string `json:"serviceAddresses"`
	ServiceAddressesIPv6 string `json:"serviceAddressesIPv6"`
	ServiceNodePortRange string `json:"serviceNodePortRange"`
	NodePrefix           int    `json:"nodePrefix"`
	NodePrefixIPv6       int    `json:"nodePrefixIPv6"`
	KubeProxyMode        string `json:"kubeProxyMode"`
	KubeProxyReplacement bool   `json:"kubeProxyReplacement"`
	StrictARP            bool   `json:"strictARP"`
}

// ContainerdCfg 保存 containerd 运行时和 pause 镜像配置。
type ContainerdCfg struct {
	SandboxImageRepo string `json:"sandboxImageRepo"`
	SandboxImageTag  string `json:"sandboxImageTag"`
	RegistryMirror   string `json:"registryMirror"`
}

// NetworkConfig 保存网络插件模式和镜像仓库前缀。
type NetworkConfig struct {
	CalicoMode      string `json:"calicoMode"`
	FlannelMode     string `json:"flannelMode"`
	CalicoRegistry  string `json:"calicoRegistry"`
	CiliumRegistry  string `json:"ciliumRegistry"`
	FlannelRegistry string `json:"flannelRegistry"`
	AppsRegistry    string `json:"appsRegistry"`
}

// AddonConfig 控制 K8s 内置应用是否部署。
// 原脚本的 CoreDNS 原本无条件部署，归档副本中已补充 coredns.enabled 开关。
type AddonConfig struct {
	Helm                bool `json:"helm"`
	CoreDNS             bool `json:"coreDNS"`
	NodeLocalDNS        bool `json:"nodeLocalDNS"`
	MetricsServer       bool `json:"metricsServer"`
	NodeProblemDetector bool `json:"nodeProblemDetector"`
	NvidiaDevicePlugin  bool `json:"nvidiaDevicePlugin"`
}

// NodeGroups 对应 inventory 中的 etcd/master/worker/haproxy 分组。
// 单节点模式会把 single 节点展开到 etcd、master、worker 三组。
type NodeGroups struct {
	Single  Node          `json:"single"`
	Etcd    []Node        `json:"etcd"`
	Master  []Node        `json:"master"`
	Worker  []Node        `json:"worker"`
	Haproxy []HaproxyNode `json:"haproxy"`
}

// Node 是 etcd/master/worker 共享的最小节点模型。
type Node struct {
	IP       string `json:"ip"`
	Hostname string `json:"hostname"`
	GPU      bool   `json:"gpu"`
}

// HaproxyNode 对应 inventory 中 haproxy 分组的 Keepalived 参数。
type HaproxyNode struct {
	IP       string `json:"ip"`
	Hostname string `json:"hostname"`
	Type     string `json:"type"`
	Priority int    `json:"priority"`
}

// DiskConfig 对应 fdisk.yml/reset.yml 的危险操作参数。
// Disk/Dir/PartitionNum 会直接影响格式化和挂载动作。
type DiskConfig struct {
	Disk          string `json:"disk"`
	Dir           string `json:"dir"`
	PartitionNum  string `json:"partitionNum"`
	Limit         string `json:"limit"`
	FlushIPTables bool   `json:"flushIPTables"`
}

// RunOptions 是 Ansible 的通用执行控制项。
// 这些字段不改变配置文件，只改变本次 playbook 的执行范围和行为。
type RunOptions struct {
	Limit     string `json:"limit"`
	Tags      string `json:"tags"`
	SkipTags  string `json:"skipTags"`
	Check     bool   `json:"check"`
	Verbosity string `json:"verbosity"`
}

// RenderResponse 是“执行前预览”的结果，也是 prepareWorkspace 写入文件的来源。
type RenderResponse struct {
	Inventory  string     `json:"inventory"`
	AllYAML    string     `json:"allYAML"`
	Packages   []Artifact `json:"packages"`
	ImagesYAML string     `json:"imagesYAML"`
	Commands   []string   `json:"commands"`
}

// Artifact 描述一个需要下载到离线归档目录的二进制包。
type Artifact struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	RelPath  string `json:"relPath"`
	Required bool   `json:"required"`
}

// SystemStatus 是控制台启动时自动探测到的控制节点状态。
// 这里刻意只暴露部署前会用到的少量信息，避免把页面做成通用监控面板。
type SystemStatus struct {
	Hostname      string            `json:"hostname"`
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	CPUCores      int               `json:"cpuCores"`
	MemoryTotalMB uint64            `json:"memoryTotalMB"`
	DiskTotalGB   uint64            `json:"diskTotalGB"`
	DiskFreeGB    uint64            `json:"diskFreeGB"`
	Tools         map[string]string `json:"tools"`
}

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	root := flag.String("root", defaultRoot(), "KubePilot root directory")
	flag.Parse()

	s, err := NewServer(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init server: %v\n", err)
		os.Exit(1)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/system", s.handleSystem)
	mux.HandleFunc("/api/defaults", s.handleDefaults)
	mux.HandleFunc("/api/render", s.handleRender)
	mux.HandleFunc("/api/jobs", s.handleJobs)
	mux.HandleFunc("/api/jobs/", s.handleJobDetail)
	mux.HandleFunc("/api/archives", s.handleArchives)
	mux.HandleFunc("/", s.handleStatic)

	fmt.Printf("KubePilot web console listening on %s\n", listenURL(*addr))
	fmt.Printf("root=%s\n", s.root)
	if err := http.ListenAndServe(*addr, withCORS(mux)); err != nil {
		fmt.Fprintf(os.Stderr, "server stopped: %v\n", err)
		os.Exit(1)
	}
}

// NewServer 校验目录结构并创建运行时目录。
// 只要 ansible/cluster.yml 存在，后端就认为归档脚本可用。
// listenURL 把 net/http 的监听地址转换成便于阅读的 URL。
// ":8080" 表示监听所有网卡；"127.0.0.1:8080" 这类完整地址则保持原样。
func listenURL(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "http://0.0.0.0" + addr
	}
	return "http://" + addr
}

func NewServer(root string) (*Server, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	s := &Server{
		root:       abs,
		ansibleDir: filepath.Join(abs, "ansible"),
		archiveDir: filepath.Join(abs, "archives"),
		runtimeDir: filepath.Join(abs, "runtime"),
		jobs:       map[string]*Job{},
	}
	for _, dir := range []string{s.ansibleDir, s.archiveDir, filepath.Join(s.archiveDir, "offline"), filepath.Join(s.runtimeDir, "jobs")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(filepath.Join(s.ansibleDir, "cluster.yml")); err != nil {
		return nil, fmt.Errorf("ansible scripts not found under %s", s.ansibleDir)
	}
	return s, nil
}

// defaultRoot 允许二进制在工程根目录或 server/ 目录启动。
// 服务器部署时也可以通过 KUBEPILOT_ROOT 明确指定根目录。
func defaultRoot() string {
	if env := os.Getenv("KUBEPILOT_ROOT"); env != "" {
		return env
	}
	cwd, _ := os.Getwd()
	if fileExists(filepath.Join(cwd, "ansible", "cluster.yml")) {
		return cwd
	}
	if filepath.Base(cwd) == "server" && fileExists(filepath.Join(filepath.Dir(cwd), "ansible", "cluster.yml")) {
		return filepath.Dir(cwd)
	}
	return cwd
}

// defaultNodeHostname 生成适合 Kubernetes 节点使用的默认主机名。
// 这样新服务器第一次打开 Web 时会带出本机主机名，用户仍然可以在执行前覆盖它。
func defaultNodeHostname() string {
	hostname, err := os.Hostname()
	if err != nil {
		return "master-001"
	}
	hostname = strings.ToLower(strings.TrimSpace(hostname))
	var b strings.Builder
	lastDash := false
	for _, r := range hostname {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlphaNum {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	cleaned := strings.Trim(b.String(), "-")
	if cleaned == "" {
		return "master-001"
	}
	return cleaned
}

// primaryIPv4 优先探测真实节点地址，跳过 loopback、容器网桥、CNI 设备和 link-local 地址。
// 返回值只作为 Web 表单默认值，最终正确性仍由 Ansible 连通性和预检任务验证。
func primaryIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		name := strings.ToLower(iface.Name)
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || skipDefaultInterface(name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip := addrIP(addr)
			if ip == nil {
				continue
			}
			v4 := ip.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			return v4.String()
		}
	}
	return ""
}

func skipDefaultInterface(name string) bool {
	prefixes := []string{"docker", "br-", "cni", "flannel", "cilium", "cali", "veth", "kube", "tunl"}
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func addrIP(addr net.Addr) net.IP {
	switch v := addr.(type) {
	case *net.IPNet:
		return v.IP
	case *net.IPAddr:
		return v.IP
	default:
		return nil
	}
}

// withCORS 让前端开发服务器可以直接调用后端 API。
// 生产构建后静态文件由同一个 Go 进程托管，CORS 只是保留开发便利。
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleHealth 返回后端当前使用的关键路径，便于部署后快速确认目录。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"root":       s.root,
		"ansibleDir": s.ansibleDir,
		"archiveDir": s.archiveDir,
	})
}

// handleSystem 自动探测当前运行 Web 后端的控制节点状态。
// 它只做本机只读检查，不会 SSH 到目标 K8s 节点，也不会改动系统配置。
func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.collectSystemStatus())
}

// handleDefaults 把默认配置和可执行操作返回给前端。
// 默认值来自 defaultConfig，再由用户在页面上调整。
func (s *Server) handleDefaults(w http.ResponseWriter, r *http.Request) {
	cfg := s.defaultConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"config": cfg,
		"operations": []map[string]string{
			{"id": "download", "name": "下载离线包"},
			{"id": "render", "name": "仅生成配置"},
			{"id": "syntax", "name": "语法检查"},
			{"id": "ping", "name": "连通测试"},
			{"id": "facts", "name": "节点概览"},
			{"id": "deploy", "name": "部署集群"},
			{"id": "fdisk", "name": "格式化并挂载数据盘"},
			{"id": "certificates", "name": "生成并分发证书"},
			{"id": "healthcheck", "name": "组件健康检查"},
			{"id": "reset", "name": "清理/重置节点"},
		},
	})
}

// handleRender 只生成文本预览，不启动下载或 Ansible。
// 前端表单每次变化都会调用它，所以这里保持轻量。
func (s *Server) handleRender(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var cfg DeployConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	cfg = s.normalizeConfig(cfg)
	resp, err := s.render(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleJobs 支持列出历史任务和创建新任务。
// 创建任务后立即返回 job id，实际执行放到 goroutine 中。
func (s *Server) handleJobs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		jobs := make([]*Job, 0, len(s.jobs))
		for _, job := range s.jobs {
			cp := *job
			jobs = append(jobs, &cp)
		}
		s.mu.Unlock()
		sort.Slice(jobs, func(i, j int) bool {
			return jobs[i].StartedAt.After(jobs[j].StartedAt)
		})
		writeJSON(w, http.StatusOK, jobs)
	case http.MethodPost:
		var req JobRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		req.Config = s.normalizeConfig(req.Config)
		job, err := s.startJob(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, job)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleJobDetail 返回任务状态或任务日志。
// /api/jobs/<id> 返回 JSON，/api/jobs/<id>/log 返回纯文本日志。
func (s *Server) handleJobDetail(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	s.mu.Lock()
	job := s.jobs[id]
	s.mu.Unlock()
	if job == nil {
		http.NotFound(w, r)
		return
	}
	if len(parts) > 1 && parts[1] == "log" {
		data, err := os.ReadFile(job.LogPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(data)
		return
	}
	cp := *job
	writeJSON(w, http.StatusOK, &cp)
}

// handleArchives 列出已经归档到本地的离线包。
// 这个接口给后续页面扩展“归档浏览/校验”预留。
func (s *Server) handleArchives(w http.ResponseWriter, r *http.Request) {
	root := filepath.Join(s.archiveDir, "offline")
	var entries []map[string]any
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, _ := d.Info()
		rel, _ := filepath.Rel(root, path)
		entries = append(entries, map[string]any{
			"path":       filepath.ToSlash(rel),
			"size":       info.Size(),
			"modifiedAt": info.ModTime(),
		})
		return nil
	})
	writeJSON(w, http.StatusOK, entries)
}

// handleStatic 在生产模式下托管 Vue 构建产物。
// 如果 web/dist 不存在，会提示先构建前端。
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	dist := filepath.Join(s.root, "web", "dist")
	if fileExists(filepath.Join(dist, "index.html")) {
		path := filepath.Join(dist, filepath.Clean(strings.TrimPrefix(r.URL.Path, "/")))
		if !strings.HasPrefix(path, dist) {
			http.NotFound(w, r)
			return
		}
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			http.ServeFile(w, r, path)
			return
		}
		http.ServeFile(w, r, filepath.Join(dist, "index.html"))
		return
	}
	http.Error(w, "web/dist not found; run npm install && npm run build in web", http.StatusNotFound)
}

// startJob 做危险操作确认、创建日志文件、登记任务，然后异步执行。
func (s *Server) startJob(req JobRequest) (*Job, error) {
	if req.Operation == "" {
		return nil, errors.New("operation is required")
	}
	if err := validateConfig(req.Config); err != nil {
		return nil, err
	}
	if req.Operation == "fdisk" && strings.ToUpper(req.Confirm) != "FORMAT" {
		return nil, errors.New("fdisk requires confirmation text FORMAT")
	}
	if req.Operation == "reset" && strings.ToUpper(req.Confirm) != "RESET" {
		return nil, errors.New("reset requires confirmation text RESET")
	}

	id := newID()
	logPath := filepath.Join(s.runtimeDir, "jobs", id, "task.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		return nil, err
	}
	job := &Job{
		ID:        id,
		Operation: req.Operation,
		Status:    "running",
		StartedAt: time.Now(),
		LogPath:   logPath,
	}
	s.mu.Lock()
	s.jobs[id] = job
	s.mu.Unlock()

	go s.runJob(context.Background(), job, req)
	cp := *job
	return &cp, nil
}

// runJob 是任务 goroutine 的入口，负责把错误转换成任务状态。
func (s *Server) runJob(ctx context.Context, job *Job, req JobRequest) {
	if err := s.executeJob(ctx, job, req); err != nil {
		job.writeLog("ERROR: %v", err)
		s.finishJob(job, "failed", err)
		return
	}
	s.finishJob(job, "succeeded", nil)
}

// executeJob 根据 operation 分发到具体动作。
// 下载包使用 Go 原生 HTTP；部署类动作统一进入 Ansible。
func (s *Server) executeJob(ctx context.Context, job *Job, req JobRequest) error {
	job.writeLog("KubePilot task %s started", job.ID)
	job.writeLog("operation=%s profile=%s mode=%s", req.Operation, req.Config.ProfileName, req.Config.DeploymentMode)

	switch req.Operation {
	case "download":
		resp, err := s.render(req.Config)
		if err != nil {
			return err
		}
		return s.downloadArtifacts(ctx, job, req.Config, resp)
	case "render":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		job.WorkDir = workDir
		job.writeLog("generated workspace: %s", workDir)
		return nil
	case "deploy":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		args := []string{"cluster.yml", "-i", "inventory"}
		skipTags := deploymentSkipTags(req.Config)
		if req.Config.Run.SkipTags != "" {
			skipTags = joinCSV(skipTags, req.Config.Run.SkipTags)
		}
		if skipTags != "" {
			args = append(args, "--skip-tags="+skipTags)
		}
		run := req.Config.Run
		run.SkipTags = ""
		args = appendRunOptions(args, run, true)
		return s.runCommand(ctx, job, workDir, "ansible-playbook", args...)
	case "syntax":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		return s.runCommand(ctx, job, workDir, "ansible-playbook", "cluster.yml", "-i", "inventory", "--syntax-check")
	case "ping":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		args := []string{"-i", "inventory", "all", "-m", "ping"}
		if req.Config.Run.Limit != "" {
			args = append(args, "-l", req.Config.Run.Limit)
		}
		args = appendVerbosity(args, req.Config.Run.Verbosity)
		return s.runCommand(ctx, job, workDir, "ansible", args...)
	case "facts":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		return s.collectNodeFacts(ctx, job, workDir, req.Config.Run)
	case "fdisk":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		args := []string{"fdisk.yml", "-i", "inventory", "-e", fmt.Sprintf("disk=%s dir=%s num=%s", req.Config.Disk.Disk, req.Config.Disk.Dir, req.Config.Disk.PartitionNum)}
		limit := firstNonEmpty(req.Config.Disk.Limit, req.Config.Run.Limit)
		if limit != "" {
			args = append(args, "-l", limit)
		}
		run := req.Config.Run
		run.Limit = ""
		args = appendRunOptions(args, run, false)
		return s.runCommand(ctx, job, workDir, "ansible-playbook", args...)
	case "reset":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		args := []string{"reset.yml", "-i", "inventory", "-e", "reset_confirmation=true", "-e", fmt.Sprintf("flush_iptables=%t", req.Config.Disk.FlushIPTables)}
		limit := firstNonEmpty(req.Config.Disk.Limit, req.Config.Run.Limit)
		if limit != "" {
			args = append(args, "-l", limit)
		}
		run := req.Config.Run
		run.Limit = ""
		args = appendRunOptions(args, run, false)
		return s.runCommand(ctx, job, workDir, "ansible-playbook", args...)
	case "certificates":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		args := []string{"cluster.yml", "-i", "inventory", "-t", joinCSV("certificates,dis_certs", req.Config.Run.Tags)}
		args = appendRunOptions(args, req.Config.Run, false)
		return s.runCommand(ctx, job, workDir, "ansible-playbook", args...)
	case "healthcheck":
		workDir, err := s.prepareWorkspace(job.ID, req.Config)
		if err != nil {
			return err
		}
		args := []string{"cluster.yml", "-i", "inventory", "-t", joinCSV("healthcheck", req.Config.Run.Tags)}
		args = appendRunOptions(args, req.Config.Run, false)
		return s.runCommand(ctx, job, workDir, "ansible-playbook", args...)
	default:
		return fmt.Errorf("unknown operation %q", req.Operation)
	}
}

// collectNodeFacts 采集和 K8s 部署相关的节点摘要。
// 它不是资产管理，只输出系统、内核、架构、CPU、内存、关键挂载点和运行时状态。
func (s *Server) collectNodeFacts(ctx context.Context, job *Job, workDir string, run RunOptions) error {
	limitArgs := []string{}
	if run.Limit != "" {
		limitArgs = append(limitArgs, "-l", run.Limit)
	}
	verbosity := []string{}
	verbosity = appendVerbosity(verbosity, run.Verbosity)

	job.writeLog("== Ansible connectivity ==")
	args := append([]string{"-i", "inventory", "all"}, limitArgs...)
	args = append(args, "-m", "ping")
	args = append(args, verbosity...)
	if err := s.runCommand(ctx, job, workDir, "ansible", args...); err != nil {
		return err
	}

	job.writeLog("== Node facts: OS, kernel, arch, CPU, memory ==")
	setupArgs := append([]string{"-i", "inventory", "all"}, limitArgs...)
	setupArgs = append(setupArgs, "-m", "setup", "-a", "filter=ansible_distribution,ansible_distribution_version,ansible_os_family,ansible_kernel,ansible_architecture,ansible_processor_vcpus,ansible_memtotal_mb,ansible_mounts")
	setupArgs = append(setupArgs, verbosity...)
	if err := s.runCommand(ctx, job, workDir, "ansible", setupArgs...); err != nil {
		return err
	}

	job.writeLog("== Deploy-relevant shell summary: cgroup, disks, runtime, kubectl ==")
	shell := "printf 'cgroup: '; stat -fc %T /sys/fs/cgroup/; printf '\\nCPU: '; nproc; printf 'Memory:\\n'; free -h; printf '\\nDisks:\\n'; df -hT / /var/lib/etcd /var/lib/containerd /var/lib/kubelet /var/log/pods 2>/dev/null || df -hT /; printf '\\nRuntime:\\n'; (containerd --version 2>/dev/null || true); (crictl version 2>/dev/null || true); (kubectl version --client=true 2>/dev/null || true)"
	shellArgs := append([]string{"-i", "inventory", "all"}, limitArgs...)
	shellArgs = append(shellArgs, "-m", "shell", "-a", shell)
	shellArgs = append(shellArgs, verbosity...)
	return s.runCommand(ctx, job, workDir, "ansible", shellArgs...)
}

// finishJob 在任务结束时写入最终状态。
func (s *Server) finishJob(job *Job, status string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job.Status = status
	job.FinishedAt = time.Now()
	if err != nil {
		job.Error = err.Error()
	}
}

// runCommand 启动外部命令并实时把 stdout/stderr 追加到任务日志。
// Ansible 日志使用纯文本，前端可以直接轮询展示。
func (s *Server) runCommand(ctx context.Context, job *Job, workDir, name string, args ...string) error {
	job.WorkDir = workDir
	job.Command = append([]string{name}, args...)
	job.writeLog("workdir: %s", workDir)
	job.writeLog("command: %s", strings.Join(job.Command, " "))

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "ANSIBLE_FORCE_COLOR=false", "ANSIBLE_HOST_KEY_CHECKING=false")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go scanPipe(&wg, stdout, job)
	go scanPipe(&wg, stderr, job)
	wg.Wait()
	if err := cmd.Wait(); err != nil {
		return err
	}
	return nil
}

// scanPipe 把命令输出逐行写入 job log，避免大输出一次性占用内存。
func scanPipe(wg *sync.WaitGroup, r io.Reader, job *Job) {
	defer wg.Done()
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 0, 1024*1024)
	scanner.Buffer(buf, 10*1024*1024)
	for scanner.Scan() {
		job.writeLog("%s", scanner.Text())
	}
}

// writeLog 追加带时间戳的日志行。
func (job *Job) writeLog(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	line = fmt.Sprintf("[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), line)
	_ = os.MkdirAll(filepath.Dir(job.LogPath), 0755)
	f, err := os.OpenFile(job.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

// downloadArtifacts 将本次方案需要的二进制包下载到 archives/offline/<profile>。
// 同时写入 inventory、group_vars/all.yml、images.yaml、manifest.json，保证归档可追溯。
func (s *Server) downloadArtifacts(ctx context.Context, job *Job, cfg DeployConfig, rendered RenderResponse) error {
	dest := s.archiveDest(cfg)
	job.WorkDir = dest
	if err := os.MkdirAll(dest, 0755); err != nil {
		return err
	}
	job.writeLog("offline archive: %s", dest)
	for i, artifact := range rendered.Packages {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		target := filepath.Join(dest, filepath.FromSlash(artifact.RelPath))
		job.writeLog("package %d/%d: %s", i+1, len(rendered.Packages), artifact.Name)
		if err := downloadFile(ctx, artifact.URL, target, job); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(dest, "group_vars"), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dest, "inventory"), []byte(rendered.Inventory), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dest, "group_vars", "all.yml"), []byte(rendered.AllYAML), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dest, "images.yaml"), []byte(rendered.ImagesYAML), 0644); err != nil {
		return err
	}
	manifest, _ := json.MarshalIndent(map[string]any{
		"profile":   cfg.ProfileName,
		"createdAt": time.Now(),
		"artifacts": rendered.Packages,
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(dest, "manifest.json"), manifest, 0644); err != nil {
		return err
	}
	job.writeLog("wrote manifest.json and images.yaml")
	return nil
}

// downloadFile 支持断点之外的幂等行为：目标文件已存在且大小大于 0 时跳过。
// 下载过程中先写 .part 文件，完成后再 rename，避免留下半成品文件名。
func downloadFile(ctx context.Context, url, target string, job *Job) error {
	if st, err := os.Stat(target); err == nil && st.Size() > 0 {
		job.writeLog("exists, skip: %s (%d bytes)", target, st.Size())
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download %s failed: %s", url, resp.Status)
	}
	tmp := target + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	job.writeLog("downloaded: %s (%d bytes)", target, written)
	return nil
}

// prepareWorkspace 为每次 Ansible 执行准备独立工作目录。
// 这样用户可以复查某次任务到底用了哪份配置。
func (s *Server) prepareWorkspace(id string, cfg DeployConfig) (string, error) {
	workDir := filepath.Join(s.runtimeDir, "jobs", id, "workspace")
	if err := copyDir(s.ansibleDir, workDir); err != nil {
		return "", err
	}
	rendered, err := s.render(cfg)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(workDir, "group_vars"), 0755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(workDir, "inventory"), []byte(rendered.Inventory), 0644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(workDir, "group_vars", "all.yml"), []byte(rendered.AllYAML), 0644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(workDir, "images.yaml"), []byte(rendered.ImagesYAML), 0644); err != nil {
		return "", err
	}
	preview, _ := json.MarshalIndent(rendered.Packages, "", "  ")
	_ = os.WriteFile(filepath.Join(workDir, "packages.json"), preview, 0644)
	return workDir, nil
}

// render 生成 inventory、all.yml、离线包清单、镜像清单和命令预览。
func (s *Server) render(cfg DeployConfig) (RenderResponse, error) {
	if err := validateConfig(cfg); err != nil {
		return RenderResponse{}, err
	}
	all, err := os.ReadFile(filepath.Join(s.ansibleDir, "group_vars", "all.yml"))
	if err != nil {
		return RenderResponse{}, err
	}
	allYAML := s.renderAllYAML(string(all), cfg)
	inventory := renderInventory(cfg)
	packages := packageList(cfg)
	images := imagesYAML(cfg)
	return RenderResponse{
		Inventory:  inventory,
		AllYAML:    allYAML,
		Packages:   packages,
		ImagesYAML: images,
		Commands:   commandsFor(cfg),
	}, nil
}

// renderAllYAML 在原 all.yml 模板基础上替换少量标量配置。
// 为了保护原脚本结构，这里不重新序列化 YAML，只做路径感知的行级替换。
func (s *Server) renderAllYAML(src string, cfg DeployConfig) string {
	dest := s.archiveDest(cfg)
	updates := map[string]string{
		"download.arch":                        q(cfg.DownloadArch),
		"download.dest":                        q(dest),
		"system.timezone":                      q(cfg.System.Timezone),
		"system.allow_password_authentication": boolYAML(cfg.System.AllowPasswordAuthentication),
		"system.ssh_key_path":                  q(cfg.System.SSHKeyPath),
		"system.firewalld_enabled":             boolYAML(cfg.System.FirewalldEnabled),
		"system.selinux_enabled":               boolYAML(cfg.System.SELinuxEnabled),
		"system.ntp_enabled":                   boolYAML(cfg.System.NTPEnabled),
		"loadbalance.ip":                       q(cfg.LoadBalancer.IP),
		"loadbalance.port":                     strconv.Itoa(cfg.LoadBalancer.Port),
		"etcd.version":                         q(cfg.Versions.Etcd),
		"kubernetes.version":                   q(cfg.Versions.Kubernetes),
		"kubernetes.ipv4_stack":                boolYAML(cfg.Kubernetes.IPv4Stack),
		"kubernetes.ipv6_stack":                boolYAML(cfg.Kubernetes.IPv6Stack),
		"kubernetes.pods_subnet":               q(cfg.Kubernetes.PodsSubnet),
		"kubernetes.pods_subnet_ipv6":          q(cfg.Kubernetes.PodsSubnetIPv6),
		"kubernetes.service_addresses":         q(cfg.Kubernetes.ServiceAddresses),
		"kubernetes.service_addresses_ipv6":    q(cfg.Kubernetes.ServiceAddressesIPv6),
		"kubernetes.service_node_port_range":   q(cfg.Kubernetes.ServiceNodePortRange),
		"kubernetes.node_prefix":               strconv.Itoa(cfg.Kubernetes.NodePrefix),
		"kubernetes.node_prefix_ipv6":          strconv.Itoa(cfg.Kubernetes.NodePrefixIPv6),
		"kubernetes.proxy.mode":                q(cfg.Kubernetes.KubeProxyMode),
		"kubernetes.proxy.replacement":         boolYAML(cfg.Kubernetes.KubeProxyReplacement),
		"kubernetes.proxy.strict_arp":          boolYAML(cfg.Kubernetes.StrictARP),
		"cniplugins.version":                   q(cfg.Versions.CNIPlugins),
		"critools.version":                     q(cfg.Versions.CRITools),
		"runc.version":                         q(cfg.Versions.Runc),
		"containerd.version":                   q(cfg.Versions.Containerd),
		"containerd.cri.sandbox_image.repo":    q(cfg.Containerd.SandboxImageRepo),
		"containerd.cri.sandbox_image.tag":     q(cfg.Containerd.SandboxImageTag),
		"helm.enabled":                         boolYAML(cfg.Addons.Helm || cfg.NetworkPlugin == "cilium"),
		"helm.version":                         q(cfg.Versions.Helm),
		"network_plugin":                       q(cfg.NetworkPlugin),
		"flannel.version":                      q(cfg.Versions.Flannel),
		"flannel.plugin_version":               q(cfg.Versions.FlannelCNIPlugin),
		"flannel.registry":                     q(cfg.Network.FlannelRegistry),
		"flannel.network_mode":                 q(cfg.Network.FlannelMode),
		"calico.version":                       q(cfg.Versions.Calico),
		"calico.registry":                      q(cfg.Network.CalicoRegistry),
		"calico.network_mode":                  q(cfg.Network.CalicoMode),
		"cilium.version":                       q(cfg.Versions.Cilium),
		"cilium.registry":                      q(cfg.Network.CiliumRegistry),
		"coredns.version":                      q(cfg.Versions.CoreDNS),
		"coredns.enabled":                      boolYAML(cfg.Addons.CoreDNS),
		"coredns.registry":                     q(cfg.Network.AppsRegistry),
		"nodelocaldns.enabled":                 boolYAML(cfg.Addons.NodeLocalDNS),
		"nodelocaldns.version":                 q(cfg.Versions.NodeLocalDNS),
		"nodelocaldns.registry":                q(cfg.Network.AppsRegistry),
		"metrics_server.enabled":               boolYAML(cfg.Addons.MetricsServer),
		"metrics_server.version":               q(cfg.Versions.MetricsServer),
		"metrics_server.replicas":              strconv.Itoa(metricsServerReplicas(cfg)),
		"metrics_server.registry":              q(cfg.Network.AppsRegistry),
		"npd.enabled":                          boolYAML(cfg.Addons.NodeProblemDetector),
		"npd.version":                          q(cfg.Versions.NodeProblemDetector),
		"npd.registry":                         q(cfg.Network.AppsRegistry),
		"nvidia_device_plugin.enabled":         boolYAML(cfg.Addons.NvidiaDevicePlugin),
		"nvidia_device_plugin.version":         q(cfg.Versions.NvidiaDevicePlugin),
		"nvidia_device_plugin.registry":        q(cfg.Network.AppsRegistry),
	}
	for path, value := range updates {
		src = replaceScalar(src, strings.Split(path, "."), value)
	}
	src = replaceFlatKey(src, "image.repository", q(strings.TrimRight(cfg.Network.CiliumRegistry, "/")+"/cilium"))
	src = replaceFlatKey(src, "operator.image.repository", q(strings.TrimRight(cfg.Network.CiliumRegistry, "/")+"/operator"))
	src = replaceFlatKey(src, "hubble.relay.image.repository", q(strings.TrimRight(cfg.Network.CiliumRegistry, "/")+"/hubble-relay"))
	if cfg.LoadBalancer.DomainName != "" {
		src = ensureScalarAfter(src, []string{"loadbalance"}, "domain_name", q(cfg.LoadBalancer.DomainName))
	}
	return src
}

// renderInventory 根据单节点/集群模式生成 Ansible inventory。
func renderInventory(cfg DeployConfig) string {
	var b strings.Builder
	if cfg.DeploymentMode == "single" {
		node := cfg.Nodes.Single
		if node.Hostname == "" {
			node.Hostname = "node-001"
		}
		b.WriteString("# Generated by KubePilot\n")
		b.WriteString("[etcd]\n")
		b.WriteString(fmt.Sprintf("%s hostname=%s\n\n", node.IP, node.Hostname))
		if cfg.LoadBalancer.Enabled && !cfg.UseExternalLB {
			b.WriteString("[haproxy]\n")
			b.WriteString(fmt.Sprintf("%s hostname=%s type=MASTER priority=100\n\n", node.IP, node.Hostname))
		} else {
			b.WriteString("[haproxy]\n\n")
		}
		b.WriteString("[master]\n")
		b.WriteString(fmt.Sprintf("%s hostname=%s\n\n", node.IP, node.Hostname))
		b.WriteString("[worker]\n")
		b.WriteString(fmt.Sprintf("%s hostname=%s gpu=%t\n", node.IP, node.Hostname, node.GPU))
		return b.String()
	}

	b.WriteString("# Generated by KubePilot\n")
	b.WriteString("[etcd]\n")
	for _, n := range cfg.Nodes.Etcd {
		b.WriteString(fmt.Sprintf("%s hostname=%s\n", n.IP, n.Hostname))
	}
	b.WriteString("\n[haproxy]\n")
	if cfg.LoadBalancer.Enabled && !cfg.UseExternalLB {
		for _, n := range cfg.Nodes.Haproxy {
			b.WriteString(fmt.Sprintf("%s hostname=%s type=%s priority=%d\n", n.IP, n.Hostname, n.Type, n.Priority))
		}
	}
	b.WriteString("\n[master]\n")
	for _, n := range cfg.Nodes.Master {
		b.WriteString(fmt.Sprintf("%s hostname=%s\n", n.IP, n.Hostname))
	}
	b.WriteString("\n[worker]\n")
	for _, n := range cfg.Nodes.Worker {
		b.WriteString(fmt.Sprintf("%s hostname=%s gpu=%t\n", n.IP, n.Hostname, n.GPU))
	}
	return b.String()
}

// packageList 返回需要下载到本地归档的二进制包。
// 镜像不在这里直接 pull，而是通过 images.yaml 和 sync-images.sh 后续处理。
func packageList(cfg DeployConfig) []Artifact {
	arch := cfg.DownloadArch
	k8s := cfg.Versions.Kubernetes
	etcd := cfg.Versions.Etcd
	var out []Artifact
	add := func(name, url, rel string, required bool) {
		out = append(out, Artifact{Name: name, URL: url, RelPath: rel, Required: required})
	}
	add("etcd", fmt.Sprintf("https://files.m.daocloud.io/github.com/etcd-io/etcd/releases/download/%s/etcd-%s-linux-%s.tar.gz", etcd, etcd, arch), fmt.Sprintf("etcd/%s/etcd-%s-linux-%s.tar.gz", etcd, etcd, arch), true)
	for _, bin := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubelet", "kube-proxy", "kubectl"} {
		add(bin, fmt.Sprintf("https://files.m.daocloud.io/dl.k8s.io/%s/bin/linux/%s/%s", k8s, arch, bin), fmt.Sprintf("kubernetes/%s/bin/linux/%s/%s", k8s, arch, bin), true)
	}
	add("runc", fmt.Sprintf("https://files.m.daocloud.io/github.com/opencontainers/runc/releases/download/%s/runc.%s", cfg.Versions.Runc, arch), fmt.Sprintf("runc/%s/runc.%s", cfg.Versions.Runc, arch), true)
	add("cni-plugins", fmt.Sprintf("https://files.m.daocloud.io/github.com/containernetworking/plugins/releases/download/%s/cni-plugins-linux-%s-%s.tgz", cfg.Versions.CNIPlugins, arch, cfg.Versions.CNIPlugins), fmt.Sprintf("cniplugins/%s/cni-plugins-linux-%s-%s.tgz", cfg.Versions.CNIPlugins, arch, cfg.Versions.CNIPlugins), true)
	add("crictl", fmt.Sprintf("https://files.m.daocloud.io/github.com/kubernetes-sigs/cri-tools/releases/download/%s/crictl-%s-linux-%s.tar.gz", cfg.Versions.CRITools, cfg.Versions.CRITools, arch), fmt.Sprintf("critools/%s/crictl-%s-linux-%s.tar.gz", cfg.Versions.CRITools, cfg.Versions.CRITools, arch), true)
	add("containerd", fmt.Sprintf("https://files.m.daocloud.io/github.com/containerd/containerd/releases/download/v%s/containerd-%s-linux-%s.tar.gz", cfg.Versions.Containerd, cfg.Versions.Containerd, arch), fmt.Sprintf("containerd/v%s/containerd-%s-linux-%s.tar.gz", cfg.Versions.Containerd, cfg.Versions.Containerd, arch), true)
	if cfg.Addons.Helm || cfg.NetworkPlugin == "cilium" {
		add("helm", fmt.Sprintf("https://files.m.daocloud.io/get.helm.sh/helm-%s-linux-%s.tar.gz", cfg.Versions.Helm, arch), fmt.Sprintf("helm/helm-%s-linux-%s.tar.gz", cfg.Versions.Helm, arch), true)
	}
	// 原始 checks 角色会固定校验 Cilium Helm chart 文件是否存在，即便当前网络插件不是 Cilium。
	// 因此这里始终把 chart 放进离线物料，保证 Web 下载清单与原脚本预检规则完全对齐。
	chart := strings.TrimPrefix(cfg.Versions.Cilium, "v")
	add("cilium chart", fmt.Sprintf("https://files.m.daocloud.io/raw.githubusercontent.com/cilium/charts/master/cilium-%s.tgz", chart), fmt.Sprintf("cilium/cilium-%s.tgz", chart), true)
	return out
}

// imagesYAML 生成 image-syncer/skopeo/docker 可读的镜像映射清单。
// 左侧是源镜像，右侧是用户配置的目标仓库镜像。
func imagesYAML(cfg DeployConfig) string {
	type image struct{ src, dst string }
	version := cfg.Versions
	appReg := cfg.Network.AppsRegistry
	var images []image
	switch cfg.NetworkPlugin {
	case "calico":
		for _, name := range []string{"kube-controllers", "node", "cni", "typha"} {
			images = append(images, image{
				src: fmt.Sprintf("docker.io/calico/%s:%s", name, version.Calico),
				dst: fmt.Sprintf("%s/%s:%s", cfg.Network.CalicoRegistry, name, version.Calico),
			})
		}
	case "flannel":
		images = append(images, image{src: fmt.Sprintf("ghcr.io/flannel-io/flannel:%s", version.Flannel), dst: fmt.Sprintf("%s/flannel:%s", cfg.Network.FlannelRegistry, version.Flannel)})
		images = append(images, image{src: fmt.Sprintf("ghcr.io/flannel-io/flannel-cni-plugin:%s", version.FlannelCNIPlugin), dst: fmt.Sprintf("%s/flannel-cni-plugin:%s", cfg.Network.FlannelRegistry, version.FlannelCNIPlugin)})
	case "cilium":
		for _, name := range []string{"cilium", "operator-generic", "hubble-relay"} {
			dstName := name
			if name == "operator-generic" {
				dstName = "operator"
			}
			images = append(images, image{
				src: fmt.Sprintf("quay.io/cilium/%s:%s", name, version.Cilium),
				dst: fmt.Sprintf("%s/%s:%s", cfg.Network.CiliumRegistry, dstName, version.Cilium),
			})
		}
	}
	images = append(images, image{src: fmt.Sprintf("registry.aliyuncs.com/google_containers/pause:%s", cfg.Containerd.SandboxImageTag), dst: fmt.Sprintf("%s/pause:%s", appReg, cfg.Containerd.SandboxImageTag)})
	if cfg.Addons.CoreDNS {
		images = append(images, image{src: fmt.Sprintf("docker.io/coredns/coredns:%s", version.CoreDNS), dst: fmt.Sprintf("%s/coredns:%s", appReg, version.CoreDNS)})
	}
	if cfg.Addons.NodeLocalDNS {
		images = append(images, image{src: fmt.Sprintf("registry.k8s.io/dns/k8s-dns-node-cache:%s", version.NodeLocalDNS), dst: fmt.Sprintf("%s/k8s-dns-node-cache:%s", appReg, version.NodeLocalDNS)})
	}
	if cfg.Addons.MetricsServer {
		images = append(images, image{src: fmt.Sprintf("registry.k8s.io/metrics-server/metrics-server:%s", version.MetricsServer), dst: fmt.Sprintf("%s/metrics-server:%s", appReg, version.MetricsServer)})
	}
	if cfg.Addons.NodeProblemDetector {
		images = append(images, image{src: fmt.Sprintf("registry.k8s.io/node-problem-detector/node-problem-detector:%s", version.NodeProblemDetector), dst: fmt.Sprintf("%s/node-problem-detector:%s", appReg, version.NodeProblemDetector)})
	}
	if cfg.Addons.NvidiaDevicePlugin {
		images = append(images, image{src: fmt.Sprintf("nvcr.io/nvidia/k8s-device-plugin:%s", version.NvidiaDevicePlugin), dst: fmt.Sprintf("%s/k8s-device-plugin:%s", appReg, version.NvidiaDevicePlugin)})
	}
	var b strings.Builder
	for _, img := range images {
		b.WriteString(img.src)
		b.WriteString(": ")
		b.WriteString(img.dst)
		b.WriteByte('\n')
	}
	return b.String()
}

// commandsFor 给前端展示可复制的等价命令，方便用户脱离 Web 手工执行。
func commandsFor(cfg DeployConfig) []string {
	skipTags := deploymentSkipTags(cfg)
	if cfg.Run.SkipTags != "" {
		skipTags = joinCSV(skipTags, cfg.Run.SkipTags)
	}
	deploy := "ansible-playbook cluster.yml -i inventory"
	if skipTags != "" {
		deploy += " --skip-tags=" + skipTags
	}
	if cfg.Run.Tags != "" {
		deploy += " -t " + cfg.Run.Tags
	}
	if cfg.Run.Limit != "" {
		deploy += " -l " + cfg.Run.Limit
	}
	if cfg.Run.Check {
		deploy += " --check"
	}
	if cfg.Run.Verbosity != "" {
		deploy += " " + cfg.Run.Verbosity
	}
	return []string{
		"ansible-playbook download.yml",
		"ansible-playbook cluster.yml -i inventory --syntax-check",
		"ansible -i inventory all -m ping",
		deploy,
		fmt.Sprintf("ansible-playbook fdisk.yml -i inventory -e \"disk=%s dir=%s num=%s\"", cfg.Disk.Disk, cfg.Disk.Dir, cfg.Disk.PartitionNum),
		"ansible-playbook reset.yml -i inventory -e \"reset_confirmation=true flush_iptables=true\"",
	}
}

// deploymentSkipTags 根据部署模式推导默认跳过的标签。
func deploymentSkipTags(cfg DeployConfig) string {
	var tags []string
	if !cfg.LoadBalancer.Enabled || cfg.UseExternalLB || cfg.DeploymentMode == "single" {
		tags = append(tags, "haproxy", "keepalived")
	}
	if cfg.AllowMasterSchedule {
		tags = append(tags, "create_master_taint")
	}
	return strings.Join(tags, ",")
}

// metricsServerReplicas 根据部署形态给 metrics-server 一个可落地的默认副本数。
// 单节点如果使用 2 副本，会被模板里的反亲和规则卡住一个 Pending Pod；集群模式保留 2 副本。
func metricsServerReplicas(cfg DeployConfig) int {
	if cfg.DeploymentMode == "single" {
		return 1
	}
	return 2
}

// archiveDest 统一计算一个方案的离线归档目录。
func (s *Server) archiveDest(cfg DeployConfig) string {
	return filepath.Join(s.archiveDir, "offline", safeName(cfg.ProfileName))
}

// defaultConfig 是 Web 的初始模板，基于归档脚本当前默认值整理而来。
func (s *Server) defaultConfig() DeployConfig {
	singleIP := primaryIPv4()
	if singleIP == "" {
		singleIP = "10.0.0.11"
	}
	singleHostname := defaultNodeHostname()

	return DeployConfig{
		ProfileName:         "default-amd64",
		DeploymentMode:      "single",
		DownloadArch:        "amd64",
		AllowMasterSchedule: true,
		UseExternalLB:       false,
		SkipHostKeyChecking: true,
		System: SystemConfig{
			Timezone:                    "Asia/Shanghai",
			AllowPasswordAuthentication: true,
			FirewalldEnabled:            false,
			SELinuxEnabled:              false,
			NTPEnabled:                  false,
			SSHKeyPath:                  "/root/.ssh/id_rsa.pub",
		},
		LoadBalancer: LoadBalancer{Enabled: false, IP: "10.44.105.100", Port: 6443},
		Versions: VersionConfig{
			Kubernetes:          "v1.36.2",
			Etcd:                "v3.6.8",
			Containerd:          "2.3.1",
			Runc:                "v1.4.2",
			CNIPlugins:          "v1.9.1",
			CRITools:            "v1.36.0",
			Helm:                "v4.2.2",
			Calico:              "v3.32.1",
			Cilium:              "v1.19.6",
			Flannel:             "v0.28.7",
			FlannelCNIPlugin:    "v1.9.1-flannel2",
			CoreDNS:             "1.14.6",
			NodeLocalDNS:        "1.26.8",
			MetricsServer:       "v0.9.0",
			NodeProblemDetector: "v1.36.0",
			NvidiaDevicePlugin:  "v0.19.3",
		},
		Kubernetes: KubernetesNet{
			IPv4Stack:      true,
			IPv6Stack:      false,
			PodsSubnet:     "172.16.0.0/12",
			PodsSubnetIPv6: "fd85:ee78:d8a6:8607:1::/107",
			// Service 网段不能和节点所在物理/虚拟网段重叠。
			// 很多服务器默认在 192.168.x.x 内网里，因此 Web 默认使用 Kubernetes 常见的 10.96.0.0/12。
			ServiceAddresses:     "10.96.0.0/12",
			ServiceAddressesIPv6: "fd85:ee78:d8a6:8607:2::/112",
			ServiceNodePortRange: "30000-50000",
			NodePrefix:           25,
			NodePrefixIPv6:       120,
			KubeProxyMode:        "nftables",
			KubeProxyReplacement: false,
			StrictARP:            false,
		},
		Containerd: ContainerdCfg{
			SandboxImageRepo: "registry.cn-hangzhou.aliyuncs.com/devops-system/pause",
			SandboxImageTag:  "3.10.2",
			RegistryMirror:   "https://registry-1.docker.io",
		},
		NetworkPlugin: "calico",
		Network: NetworkConfig{
			CalicoMode:      "ipip",
			FlannelMode:     "vxlan",
			CalicoRegistry:  "registry.cn-hangzhou.aliyuncs.com/devops-system",
			CiliumRegistry:  "registry.cn-hangzhou.aliyuncs.com/devops-system",
			FlannelRegistry: "registry.cn-hangzhou.aliyuncs.com/devops-system",
			AppsRegistry:    "registry.cn-hangzhou.aliyuncs.com/devops-system",
		},
		Addons: AddonConfig{
			Helm:                true,
			CoreDNS:             true,
			NodeLocalDNS:        true,
			MetricsServer:       true,
			NodeProblemDetector: false,
			NvidiaDevicePlugin:  false,
		},
		Nodes: NodeGroups{
			Single: Node{IP: singleIP, Hostname: singleHostname, GPU: false},
			Etcd: []Node{
				{IP: "10.0.0.1", Hostname: "etcd-001"},
				{IP: "10.0.0.2", Hostname: "etcd-002"},
				{IP: "10.0.0.3", Hostname: "etcd-003"},
			},
			Master: []Node{
				{IP: "10.0.0.11", Hostname: "master-001"},
				{IP: "10.0.0.12", Hostname: "master-002"},
				{IP: "10.0.0.13", Hostname: "master-003"},
			},
			Worker: []Node{
				{IP: "10.0.0.21", Hostname: "worker-001"},
				{IP: "10.0.0.22", Hostname: "worker-002"},
				{IP: "10.0.0.23", Hostname: "worker-003"},
			},
			Haproxy: []HaproxyNode{
				{IP: "10.0.0.31", Hostname: "haproxy-001", Type: "MASTER", Priority: 100},
				{IP: "10.0.0.32", Hostname: "haproxy-002", Type: "BACKUP", Priority: 90},
				{IP: "10.0.0.33", Hostname: "haproxy-003", Type: "BACKUP", Priority: 80},
			},
		},
		Disk: DiskConfig{Disk: "sdb", Dir: "/data", PartitionNum: "1", FlushIPTables: true},
		Run:  RunOptions{Verbosity: ""},
	}
}

// normalizeConfig 给缺失字段补默认值，并修正少数强关联选项。
func (s *Server) normalizeConfig(cfg DeployConfig) DeployConfig {
	def := s.defaultConfig()
	if cfg.ProfileName == "" {
		cfg.ProfileName = def.ProfileName
	}
	if cfg.DeploymentMode == "" {
		cfg.DeploymentMode = def.DeploymentMode
	}
	if cfg.DownloadArch == "" {
		cfg.DownloadArch = def.DownloadArch
	}
	if cfg.System.Timezone == "" {
		cfg.System = def.System
	}
	if cfg.LoadBalancer.Port == 0 {
		cfg.LoadBalancer = def.LoadBalancer
	}
	if cfg.Versions.Kubernetes == "" {
		cfg.Versions = def.Versions
	}
	if cfg.Kubernetes.PodsSubnet == "" {
		cfg.Kubernetes = def.Kubernetes
	}
	if cfg.Containerd.SandboxImageRepo == "" {
		cfg.Containerd = def.Containerd
	}
	if cfg.NetworkPlugin == "" {
		cfg.NetworkPlugin = def.NetworkPlugin
	}
	if cfg.Network.CalicoRegistry == "" {
		cfg.Network = def.Network
	}
	if cfg.Nodes.Single.IP == "" && len(cfg.Nodes.Etcd) == 0 {
		cfg.Nodes = def.Nodes
	}
	if cfg.Disk.Disk == "" {
		cfg.Disk = def.Disk
	}
	if cfg.Run.Verbosity != "" && !isValidVerbosity(cfg.Run.Verbosity) {
		cfg.Run.Verbosity = ""
	}
	if cfg.NetworkPlugin == "cilium" {
		cfg.Addons.Helm = true
	}
	cfg.ProfileName = safeName(cfg.ProfileName)
	return cfg
}

// validateConfig 做提交前的最低限度校验，危险性更高的校验仍交给 Ansible checks。
func validateConfig(cfg DeployConfig) error {
	if cfg.ProfileName == "" {
		return errors.New("profileName is required")
	}
	if cfg.DeploymentMode != "single" && cfg.DeploymentMode != "cluster" {
		return errors.New("deploymentMode must be single or cluster")
	}
	if cfg.DownloadArch != "amd64" && cfg.DownloadArch != "arm64" {
		return errors.New("downloadArch must be amd64 or arm64")
	}
	if cfg.NetworkPlugin != "calico" && cfg.NetworkPlugin != "flannel" && cfg.NetworkPlugin != "cilium" && cfg.NetworkPlugin != "none" {
		return errors.New("networkPlugin must be calico, flannel, cilium, or none")
	}
	if cfg.DeploymentMode == "single" {
		if cfg.Nodes.Single.IP == "" {
			return errors.New("single node IP is required")
		}
		return nil
	}
	if len(cfg.Nodes.Etcd) == 0 || len(cfg.Nodes.Master) == 0 || len(cfg.Nodes.Worker) == 0 {
		return errors.New("cluster mode requires etcd, master and worker nodes")
	}
	if len(cfg.Nodes.Etcd)%2 == 0 {
		return errors.New("etcd node count should be odd")
	}
	return nil
}

// replaceScalar 在 YAML 文本中按缩进路径替换一个标量值。
// 它只处理本项目 all.yml 中常见的 key: value 形式，避免引入额外 YAML 依赖。
func replaceScalar(content string, path []string, value string) string {
	lines := strings.Split(content, "\n")
	stack := map[int]string{}
	re := regexp.MustCompile(`^(\s*)([A-Za-z0-9_]+):(?:\s.*)?$`)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") {
			continue
		}
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		indent := len(m[1])
		key := m[2]
		for k := range stack {
			if k >= indent {
				delete(stack, k)
			}
		}
		parents := stackPath(stack)
		if key == path[len(path)-1] && equalStrings(parents, path[:len(path)-1]) {
			lines[i] = fmt.Sprintf("%s%s: %s", m[1], key, value)
			return strings.Join(lines, "\n")
		}
		stack[indent] = key
	}
	return content
}

// replaceFlatKey replaces YAML lines whose key contains characters that our
// simple path parser intentionally does not treat as path separators, such as
// Cilium Helm keys named "image.repository".
func replaceFlatKey(content, key, value string) string {
	lines := strings.Split(content, "\n")
	re := regexp.MustCompile(`^(\s*)` + regexp.QuoteMeta(key) + `:\s.*$`)
	for i, line := range lines {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := re.FindStringSubmatch(line); m != nil {
			lines[i] = fmt.Sprintf("%s%s: %s", m[1], key, value)
		}
	}
	return strings.Join(lines, "\n")
}

// ensureScalarAfter 在某个父级下插入一个标量配置。
// 目前用于可选的 loadbalance.domain_name。
func ensureScalarAfter(content string, parent []string, key, value string) string {
	lines := strings.Split(content, "\n")
	stack := map[int]string{}
	re := regexp.MustCompile(`^(\s*)([A-Za-z0-9_]+):(?:\s.*)?$`)
	for i, line := range lines {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		indent := len(m[1])
		for k := range stack {
			if k >= indent {
				delete(stack, k)
			}
		}
		if equalStrings(stackPath(stack), parent[:len(parent)-1]) && m[2] == parent[len(parent)-1] {
			insert := fmt.Sprintf("%s  %s: %s", m[1], key, value)
			lines = append(lines[:i+1], append([]string{insert}, lines[i+1:]...)...)
			return strings.Join(lines, "\n")
		}
		stack[indent] = m[2]
	}
	return content
}

// stackPath 把缩进栈转换成当前 YAML 路径。
func stackPath(stack map[int]string) []string {
	var indents []int
	for indent := range stack {
		indents = append(indents, indent)
	}
	sort.Ints(indents)
	path := make([]string, 0, len(indents))
	for _, indent := range indents {
		path = append(path, stack[indent])
	}
	return path
}

// collectSystemStatus 汇总控制节点的基础运行环境。
// 控制节点指运行本 Web 后端的服务器；目标 K8s 节点仍通过 Ansible facts 单独查看。
func (s *Server) collectSystemStatus() SystemStatus {
	hostname, _ := os.Hostname()
	totalDisk, freeDisk := detectDiskGB(s.root)
	return SystemStatus{
		Hostname:      hostname,
		OS:            detectOSLabel(),
		Arch:          runtime.GOARCH,
		CPUCores:      runtime.NumCPU(),
		MemoryTotalMB: detectMemoryTotalMB(),
		DiskTotalGB:   totalDisk,
		DiskFreeGB:    freeDisk,
		Tools:         detectToolVersions(),
	}
}

// detectOSLabel 在 Linux 上优先读取发行版名称，其他系统退回 runtime.GOOS。
// 这样页面可以直接显示 Debian/Rocky/Ubuntu 等对部署排障有用的信息。
func detectOSLabel() string {
	if runtime.GOOS != "linux" {
		return runtime.GOOS
	}
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}
	return runtime.GOOS
}

// detectMemoryTotalMB 探测控制节点总内存。
// Linux 直接读 /proc/meminfo；Windows 走 PowerShell；失败时返回 0，由前端自然展示为空值。
func detectMemoryTotalMB() uint64 {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/meminfo")
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				if !strings.HasPrefix(line, "MemTotal:") {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					kb, _ := strconv.ParseUint(fields[1], 10, 64)
					return kb / 1024
				}
			}
		}
	}
	if runtime.GOOS == "windows" {
		out := runShortCommand("powershell", "-NoProfile", "-Command", "(Get-CimInstance Win32_OperatingSystem).TotalVisibleMemorySize")
		kb, _ := strconv.ParseUint(strings.TrimSpace(out), 10, 64)
		if kb > 0 {
			return kb / 1024
		}
	}
	return 0
}

// detectDiskGB 返回控制台根目录所在文件系统的总容量和剩余容量。
// 用 df/PowerShell 而不是第三方库，方便离线服务器直接编译运行。
func detectDiskGB(root string) (uint64, uint64) {
	if runtime.GOOS == "windows" {
		escapedRoot := strings.ReplaceAll(root, "'", "''")
		script := fmt.Sprintf("$d=(Get-Item -LiteralPath '%s').PSDrive; Write-Output ([uint64](($d.Used+$d.Free)/1GB)); Write-Output ([uint64]($d.Free/1GB))", escapedRoot)
		lines := nonEmptyLines(runShortCommand("powershell", "-NoProfile", "-Command", script))
		if len(lines) >= 2 {
			total, _ := strconv.ParseUint(lines[0], 10, 64)
			free, _ := strconv.ParseUint(lines[1], 10, 64)
			return total, free
		}
		return 0, 0
	}
	out := runShortCommand("df", "-Pm", root)
	lines := nonEmptyLines(out)
	if len(lines) < 2 {
		return 0, 0
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 4 {
		return 0, 0
	}
	totalMB, _ := strconv.ParseUint(fields[1], 10, 64)
	freeMB, _ := strconv.ParseUint(fields[3], 10, 64)
	return totalMB / 1024, freeMB / 1024
}

// detectToolVersions 检查运行部署动作所需的关键命令是否在 PATH 中。
// map 中存在某个 key 就表示工具可用，value 保留版本首行用于后续排障。
func detectToolVersions() map[string]string {
	tools := map[string][]string{
		"go":               {"version"},
		"node":             {"--version"},
		"npm":              {"--version"},
		"ansible":          {"--version"},
		"ansible-playbook": {"--version"},
		"python3":          {"--version"},
		"ssh":              {"-V"},
	}
	versions := map[string]string{}
	for name, args := range tools {
		binaryName := name
		path, err := exec.LookPath(binaryName)
		if err != nil && name == "python3" {
			binaryName = "python"
			path, err = exec.LookPath(binaryName)
		}
		if err != nil {
			continue
		}
		version := firstLine(runShortCommand(path, args...))
		if version == "" {
			version = path
		}
		versions[name] = version
	}
	return versions
}

// runShortCommand 执行只读探测命令，并用短超时避免页面被系统命令卡住。
func runShortCommand(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// firstLine 返回命令输出第一行，适合版本号展示。
func firstLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line
		}
	}
	return ""
}

// nonEmptyLines 去掉空行，便于解析 df/PowerShell 这类行式输出。
func nonEmptyLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// copyDir 递归复制 ansible 脚本到任务 workspace。
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

// writeJSON 是 API 统一响应 helper。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError 统一返回 {"error": "..."}，前端可以直接展示。
func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// boolYAML 把 Go bool 转成 YAML 兼容的 true/false。
func boolYAML(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// q 返回 YAML 中安全的双引号字符串。
func q(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// safeName 把方案名清洗成可用作目录名的短字符串。
func safeName(s string) string {
	re := regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	out := re.ReplaceAllString(strings.TrimSpace(s), "-")
	out = strings.Trim(out, ".-")
	if out == "" {
		return "default"
	}
	return out
}

// equalStrings 比较两个路径片段。
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// newID 生成带时间前缀的任务 ID，方便按目录排序和人工识别。
func newID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(buf[:])
}

// fileExists 判断路径是否存在且不是目录。
func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// appendRunOptions 把 Web 表单中的通用执行选项转换成 ansible-playbook 参数。
func appendRunOptions(args []string, run RunOptions, includeTags bool) []string {
	if run.Limit != "" {
		args = append(args, "-l", run.Limit)
	}
	if includeTags && run.Tags != "" {
		args = append(args, "-t", run.Tags)
	}
	if run.Check {
		args = append(args, "--check")
	}
	if run.SkipTags != "" {
		args = append(args, "--skip-tags="+run.SkipTags)
	}
	args = appendVerbosity(args, run.Verbosity)
	return args
}

// appendVerbosity 只接受 Ansible 标准详细级别，避免用户输入任意参数。
func appendVerbosity(args []string, verbosity string) []string {
	if isValidVerbosity(verbosity) {
		args = append(args, verbosity)
	}
	return args
}

// isValidVerbosity 校验 -v 到 -vvvv。
func isValidVerbosity(v string) bool {
	return v == "-v" || v == "-vv" || v == "-vvv" || v == "-vvvv"
}

// joinCSV 合并多个逗号分隔 tag 列表，并去重保序。
func joinCSV(values ...string) string {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			out = append(out, item)
		}
	}
	return strings.Join(out, ",")
}

// firstNonEmpty 返回第一个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
