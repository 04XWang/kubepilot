# scripts 目录说明

`scripts/` 保存 KubePilot 的构建、启动、依赖安装和物料处理脚本。

脚本说明:

- `build.sh`: Linux 环境构建 Vue 前端和 Go 后端。
- `build.ps1`: Windows PowerShell 环境构建 Vue 前端和 Go 后端。
- `start.sh`: Linux 环境启动 KubePilot；默认优先绑定主出口 IPv4 的 `8080`。
- `start.ps1`: Windows PowerShell 环境启动 KubePilot。
- `install-ansible-deps.sh`: 在 Linux 服务器上安装执行部署任务所需的 Ansible/Python/SSH 依赖。
- `install-offline-tools.sh`: 从 `archives/tools/` 安装已归档的 Go 和 Node.js 工具包。
- `download-default-offline.ps1`: 在联网 Windows 环境下载默认 Linux amd64 离线部署物料。
- `sync-images.sh`: 根据 `images.yaml` 同步或导出 Kubernetes 相关镜像。

