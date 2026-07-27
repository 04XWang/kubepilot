# server 目录说明

`server/` 是 KubePilot 的 Go 后端源码目录。

后端职责:

- 提供 `/api/health`、`/api/system`、`/api/defaults`、`/api/render`、`/api/jobs` 等接口。
- 自动探测控制节点主机名、系统、架构、磁盘和关键工具状态。
- 根据 Web 表单生成本次任务的 `inventory`、`group_vars/all.yml`、离线包清单和镜像清单。
- 启动 Ansible playbook 执行下载、语法检查、连通测试、节点概览、部署、格式化、证书分发、健康检查和重置操作。
- 把每次任务复制到 `runtime/jobs/<job-id>/workspace`，避免污染归档脚本。
- 在生产模式下托管 `web/dist/` 前端静态文件。

构建命令:

```bash
go build -o ../kubepilot-server .
```

