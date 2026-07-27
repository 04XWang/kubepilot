# archives 目录说明

`archives/` 用于存放 KubePilot 的本地交付物料，包括离线部署包、构建工具包和最终压缩包。

这些文件通常体积很大，尤其是 Kubernetes 二进制包和完整离线交付包。GitHub 对单文件大小有限制，因此本仓库默认不提交展开后的离线物料目录:

```text
archives/offline/
archives/tools/
```

已经验证过的最终交付包放在 `archives/deploy-packages/`，通过 Git LFS 提交:

```text
archives/deploy-packages/kubepilot-full-linux-amd64.tar.gz
archives/deploy-packages/kubepilot-web-linux-amd64.tar.gz
archives/deploy-packages/SHA256SUMS.txt
```

需要重新准备物料时，可以在联网环境中通过 Web 页面点击“下载离线包”，或执行 `scripts/download-default-offline.ps1`。生成最终交付包后，把压缩包放回 `archives/deploy-packages/` 并更新 `SHA256SUMS.txt`。
