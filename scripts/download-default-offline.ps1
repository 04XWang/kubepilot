param(
  # Profile decides archives/offline/<Profile>.
  [string]$Profile = "default-amd64",
  # Arch must match the upstream Kubernetes binary directory.
  [ValidateSet("amd64", "arm64")]
  [string]$Arch = "amd64",
  # Root points to the KubePilot package root.
  [string]$Root = (Resolve-Path "$PSScriptRoot\..").Path
)

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

# These versions mirror the archived Ansible defaults and server/defaultConfig.
# If the Web form uses different versions, run the Web "download" job instead.
$versions = @{
  Kubernetes = "v1.36.2"
  Etcd = "v3.6.8"
  Containerd = "2.3.1"
  Runc = "v1.4.2"
  CNIPlugins = "v1.9.1"
  CRITools = "v1.36.0"
  Helm = "v4.2.2"
  Cilium = "v1.19.6"
}

$dest = Join-Path $Root "archives\offline\$Profile"
New-Item -ItemType Directory -Force -Path $dest | Out-Null

# Each relative path follows ansible/download.yml, so group_vars/all.yml can point
# download.dest to this archive directory and reuse the files directly.
$items = @()
$items += @{
  Name = "etcd"
  Url = "https://files.m.daocloud.io/github.com/etcd-io/etcd/releases/download/$($versions.Etcd)/etcd-$($versions.Etcd)-linux-$Arch.tar.gz"
  Rel = "etcd/$($versions.Etcd)/etcd-$($versions.Etcd)-linux-$Arch.tar.gz"
}
foreach ($bin in @("kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubelet", "kube-proxy", "kubectl")) {
  $items += @{
    Name = $bin
    Url = "https://files.m.daocloud.io/dl.k8s.io/$($versions.Kubernetes)/bin/linux/$Arch/$bin"
    Rel = "kubernetes/$($versions.Kubernetes)/bin/linux/$Arch/$bin"
  }
}
$items += @{
  Name = "runc"
  Url = "https://files.m.daocloud.io/github.com/opencontainers/runc/releases/download/$($versions.Runc)/runc.$Arch"
  Rel = "runc/$($versions.Runc)/runc.$Arch"
}
$items += @{
  Name = "cni-plugins"
  Url = "https://files.m.daocloud.io/github.com/containernetworking/plugins/releases/download/$($versions.CNIPlugins)/cni-plugins-linux-$Arch-$($versions.CNIPlugins).tgz"
  Rel = "cniplugins/$($versions.CNIPlugins)/cni-plugins-linux-$Arch-$($versions.CNIPlugins).tgz"
}
$items += @{
  Name = "crictl"
  Url = "https://files.m.daocloud.io/github.com/kubernetes-sigs/cri-tools/releases/download/$($versions.CRITools)/crictl-$($versions.CRITools)-linux-$Arch.tar.gz"
  Rel = "critools/$($versions.CRITools)/crictl-$($versions.CRITools)-linux-$Arch.tar.gz"
}
$items += @{
  Name = "containerd"
  Url = "https://files.m.daocloud.io/github.com/containerd/containerd/releases/download/v$($versions.Containerd)/containerd-$($versions.Containerd)-linux-$Arch.tar.gz"
  Rel = "containerd/v$($versions.Containerd)/containerd-$($versions.Containerd)-linux-$Arch.tar.gz"
}
$items += @{
  Name = "helm"
  Url = "https://files.m.daocloud.io/get.helm.sh/helm-$($versions.Helm)-linux-$Arch.tar.gz"
  Rel = "helm/helm-$($versions.Helm)-linux-$Arch.tar.gz"
}
$ciliumChartVersion = $versions.Cilium.TrimStart("v")
$items += @{
  Name = "cilium-chart"
  Url = "https://files.m.daocloud.io/raw.githubusercontent.com/cilium/charts/master/cilium-$ciliumChartVersion.tgz"
  Rel = "cilium/cilium-$ciliumChartVersion.tgz"
}

function Download-ArchiveItem {
  param(
    [hashtable]$Item
  )

  $target = Join-Path $dest ($Item.Rel -replace '/', '\')
  $targetDir = Split-Path -Parent $target
  New-Item -ItemType Directory -Force -Path $targetDir | Out-Null

  if ((Test-Path -LiteralPath $target) -and ((Get-Item -LiteralPath $target).Length -gt 0)) {
    Write-Host "SKIP $($Item.Name): $target"
    return
  }

  $tmp = "$target.part"
  if (Test-Path -LiteralPath $tmp) {
    Remove-Item -LiteralPath $tmp -Force
  }

  for ($attempt = 1; $attempt -le 4; $attempt++) {
    try {
      Write-Host "GET  $($Item.Name) attempt $attempt/4: $($Item.Url)"
      Invoke-WebRequest -Uri $Item.Url -OutFile $tmp -UseBasicParsing -TimeoutSec 300
      Move-Item -LiteralPath $tmp -Destination $target -Force
      return
    } catch {
      if (Test-Path -LiteralPath $tmp) {
        Remove-Item -LiteralPath $tmp -Force
      }
      if ($attempt -eq 4) {
        throw
      }
      Start-Sleep -Seconds (5 * $attempt)
    }
  }
}

foreach ($item in $items) {
  Download-ArchiveItem -Item $item
}

# Keep metadata beside the binaries for traceability and later image export.
$items | ConvertTo-Json -Depth 4 | Set-Content -Path (Join-Path $dest "manifest.json") -Encoding UTF8

$images = @"
docker.io/calico/kube-controllers:v3.32.1: registry.cn-hangzhou.aliyuncs.com/devops-system/kube-controllers:v3.32.1
docker.io/calico/node:v3.32.1: registry.cn-hangzhou.aliyuncs.com/devops-system/node:v3.32.1
docker.io/calico/cni:v3.32.1: registry.cn-hangzhou.aliyuncs.com/devops-system/cni:v3.32.1
docker.io/calico/typha:v3.32.1: registry.cn-hangzhou.aliyuncs.com/devops-system/typha:v3.32.1
registry.aliyuncs.com/google_containers/pause:3.10.2: registry.cn-hangzhou.aliyuncs.com/devops-system/pause:3.10.2
docker.io/coredns/coredns:1.14.6: registry.cn-hangzhou.aliyuncs.com/devops-system/coredns:1.14.6
registry.k8s.io/dns/k8s-dns-node-cache:1.26.8: registry.cn-hangzhou.aliyuncs.com/devops-system/k8s-dns-node-cache:1.26.8
registry.k8s.io/metrics-server/metrics-server:v0.9.0: registry.cn-hangzhou.aliyuncs.com/devops-system/metrics-server:v0.9.0
"@
$images | Set-Content -Path (Join-Path $dest "images.yaml") -Encoding UTF8

Copy-Item -Path (Join-Path $Root "ansible\inventory") -Destination (Join-Path $dest "inventory") -Force
New-Item -ItemType Directory -Force -Path (Join-Path $dest "group_vars") | Out-Null
Copy-Item -Path (Join-Path $Root "ansible\group_vars\all.yml") -Destination (Join-Path $dest "group_vars\all.yml") -Force

Write-Host "Offline package archive ready: $dest"
