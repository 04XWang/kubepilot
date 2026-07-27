# KubePilot

KubePilot 是一个 Kubernetes 部署控制台。它把已经验证过的 Ansible 部署脚本封装成 Web 操作界面，用于选择单节点或集群部署、按需启用组件、下载和归档离线物料、生成配置、执行部署、格式化目标数据盘、重置节点和查看任务日志。

核心部署动作仍由 `ansible/` 目录中的 playbook 执行；Go 后端负责生成本次任务的 `inventory`、`group_vars/all.yml`、离线包清单、镜像清单和任务日志；Vue 前端负责参数填写、预览和操作入口。

## 界面截图

最终验收页面：

![KubePilot Web 最终验收截图](docs/截图/KubePilot-Web最终验收截图.png)

页面加载完成状态：

![KubePilot Web 加载完成截图](docs/截图/KubePilot-Web验收截图-加载完成.png)

## 目录结构

| 目录/文件 | 作用说明 |
| --- | --- |
| `ansible/` | 已验证的 Kubernetes Ansible 部署脚本目录，真实部署、重置、磁盘格式化、证书分发和健康检查都由这里的 playbook 执行。 |
| `archives/` | 本地部署物料归档目录，保存已验证交付包、SHA256 校验文件，以及本机生成的离线包和工具包。 |
| `docs/` | 中文文档和验收材料目录，包含服务器部署说明、Web 操作说明、离线物料说明、验收记录和页面截图。 |
| `scripts/` | 辅助脚本目录，包含构建、启动、安装 Ansible 依赖、安装离线工具包、下载默认离线物料和同步镜像脚本。 |
| `server/` | Go 后端源码目录，负责提供 Web API、生成 Ansible 配置、管理任务、下载物料和托管前端静态文件。 |
| `web/` | Vue 前端源码目录，负责部署参数表单、组件选择、配置预览、任务按钮、环境状态和日志展示。 |
| `.gitattributes` | Git LFS 跟踪规则，当前用于把已验证交付压缩包按 LFS 对象上传。 |
| `.gitignore` | Git 忽略规则，排除运行日志、展开后的离线物料、构建缓存和本地二进制产物。 |
| `README.md` | 项目入口说明，适合 GitHub 首页展示。 |

```text
KubePilot/
|-- ansible/              # 已归档的 Kubernetes Ansible 部署脚本
|-- archives/offline/     # Kubernetes、etcd、containerd 等离线部署物料
|-- archives/tools/       # Go、Node.js 等构建工具归档
|-- archives/deploy-packages/ # 可直接带走的完整部署包和校验文件
|-- docs/                 # 中文说明文档、验收记录和截图
|-- releases/             # 当前工作区生成的交付压缩包
|-- runtime/jobs/         # Web 任务工作目录和日志
|-- scripts/              # 构建、启动、依赖安装和镜像同步脚本
|-- server/               # Go 后端
`-- web/                  # Vue 前端
```

## 快速启动

Linux:

```bash
cd <KubePilot解压目录>
bash scripts/install-ansible-deps.sh
bash scripts/start.sh
```

如果 Web 控制台和 Kubernetes 节点在同一台服务器上，建议显式绑定节点 IP：

```bash
KUBEPILOT_ADDR=<节点IP>:8080 bash scripts/start.sh
```

Windows PowerShell:

```powershell
cd <KubePilot解压目录>
.\scripts\start.ps1 -Addr ":8080"
```

只运行已编译的 `kubepilot-server` 时，服务器不需要安装 Go 或 Node.js。Go 和 Node.js 只在重新构建前后端时使用，已归档在 `archives/tools/`。

## Web 端口

本次验收环境：

```text
外网访问: http://frp2.ccszxc.xin:64106
内网服务: 192.168.5.47:8080
```

如果部署节点同时启用 NodeLocalDNS，避免让 KubePilot 监听 `0.0.0.0:8080`。NodeLocalDNS 默认会监听 `169.254.20.10:8080` 作为健康检查端口，KubePilot 绑定节点 IP 的 `8080` 更稳。

## Web 操作流程

1. 选择单节点或集群模式。
2. 核对自动探测到的节点 IP、主机名、系统信息和工具状态。
3. 按需选择网络插件和组件，例如 Calico、CoreDNS、NodeLocalDNS、metrics-server、node-problem-detector、NVIDIA 插件。
4. 执行“下载离线包”，把部署物料归档到本地。
5. 查看右侧预览，确认 `inventory`、`all.yml`、包清单、镜像清单和命令。
6. 执行“语法检查”和“连通测试”。
7. 需要初始化数据盘时执行“格式化并挂载数据盘”。
8. 执行“部署集群”。
9. 执行“组件健康检查”并查看任务日志。

`fdisk` 和 `reset` 是危险操作，页面会要求分别输入 `FORMAT` 和 `RESET` 后才会执行。

## 离线物料

默认已归档一套 Linux amd64 物料：

```text
archives/offline/default-amd64
```

内容包括 Kubernetes、etcd、containerd、runc、CNI plugins、crictl、Helm、Cilium chart、`manifest.json` 和 `images.yaml`。

工具包归档：

```text
archives/tools/linux-amd64/go1.26.5.linux-amd64.tar.gz
archives/tools/linux-amd64/node-v24.18.0-linux-x64.tar.xz
archives/tools/windows-amd64/go1.26.5.windows-amd64.msi
```

完整部署包归档：

```text
archives/deploy-packages/kubepilot-full-linux-amd64.tar.gz
archives/deploy-packages/kubepilot-web-linux-amd64.tar.gz
archives/deploy-packages/SHA256SUMS.txt
```

更多说明见 `docs/离线物料说明.md`。

## 构建

Linux:

```bash
bash scripts/build.sh
```

Windows PowerShell:

```powershell
.\scripts\build.ps1
```

构建结果：

```text
kubepilot-server
kubepilot-server.exe
web/dist/
```

## 验收结果

本次已经在 Rocky Linux 9.6 单节点服务器完成真实部署验证：

```text
Kubernetes: v1.36.2
containerd: 2.3.1
节点: master-001 Ready
系统组件: Calico、CoreDNS、NodeLocalDNS、metrics-server 均 Running
Web healthcheck: succeeded
```

详细记录见 `docs/部署验收记录.md`。
