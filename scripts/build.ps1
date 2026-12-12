# 构建 Designer。产物只落在 bin\，run\ 存放运行期数据。
# 用法：pwsh -File scripts\build.ps1 [-OutName designer.exe]
param([string]$OutName = 'designer.exe')

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
  $version = if (Test-Path 'VERSION') { (Get-Content 'VERSION' -Raw).Trim() } else { 'dev' }
  $commit = 'none'
  try { $commit = (& git rev-parse --short HEAD 2>$null) } catch { }
  if (-not $commit) { $commit = 'none' }
  $built = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
  $pkg = 'main'
  $ldflags = "-X '$pkg.version=$version' -X '$pkg.commit=$commit' -X '$pkg.buildTime=$built' -s -w"

  $env:GOWORK = 'off'
  New-Item -ItemType Directory -Force -Path 'bin' | Out-Null
  go build -trimpath -buildvcs=false -ldflags $ldflags -o "bin\$OutName" .\cmd\designer
  if ($LASTEXITCODE -ne 0) { throw "构建失败，退出码 $LASTEXITCODE" }
  Write-Host "已生成 bin\$OutName （$version $commit）"
}
finally { Pop-Location }