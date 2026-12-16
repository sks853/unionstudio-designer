# 构建 Designer。产物只落在 bin\，run\ 存放运行期数据。
# 用法：pwsh -File scripts\build.ps1 [-OutName designer.exe]
#
# 组合模式：Designer 不自带壳子，界面、页面路由、插件管理全部来自内核
# unionstudio 的源码（go.mod 的 replace 指向它），构建时一起编译进这个二进制。
# 所以日志里必须写出内核是哪一份、哪个提交，否则「用的是不是最新内核」只能靠猜。
param([string]$OutName = 'designer.exe')

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
  $version = if (Test-Path 'VERSION') { (Get-Content 'VERSION' -Raw).Trim() } else { 'dev' }
  $commit = 'none'
  try { $commit = (& git rev-parse --short HEAD 2>$null) } catch { }
  if (-not $commit) { $commit = 'none' }

  # 内核源码的位置只从 go.mod 读，脚本不另记一份路径。
  $kernel = $null
  foreach ($line in Get-Content 'go.mod') {
    if ($line -match '^\s*replace\s+unionstudio\s*=>\s*(\S+)\s*$') { $kernel = $Matches[1] }
  }
  if (-not $kernel) { throw 'go.mod 里没有 unionstudio 的 replace 行：Designer 必须拿内核源码编译，不能单独成一套' }
  $kernelPath = [IO.Path]::GetFullPath((Join-Path $root $kernel))
  if (-not (Test-Path -LiteralPath (Join-Path $kernelPath 'go.mod'))) {
    throw "内核源码不在 $kernelPath：先把 UnionStudio 检出到该路径"
  }
  $kernelCommit = 'none'
  try { $kernelCommit = (& git -C $kernelPath rev-parse --short HEAD 2>$null) } catch { }
  if (-not $kernelCommit) { $kernelCommit = 'none' }
  if ((& git -C $kernelPath status --porcelain 2>$null)) {
    Write-Host "注意：内核工作区有未提交改动，这次产物里的内核不是任何一个干净提交（$kernelCommit + 改动）"
  }

  $built = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
  $pkg = 'main'
  $ldflags = "-X '$pkg.version=$version' -X '$pkg.commit=$commit' -X '$pkg.buildTime=$built' -s -w"

  Write-Host "构建 Designer $version（$commit），内核 unionstudio $kernelCommit"
  $env:GOWORK = 'off'
  New-Item -ItemType Directory -Force -Path 'bin' | Out-Null
  go build -trimpath -buildvcs=false -ldflags $ldflags -o "bin\$OutName" .\cmd\designer
  if ($LASTEXITCODE -ne 0) { throw "构建失败，退出码 $LASTEXITCODE" }
  Write-Host "已生成 bin\$OutName （$version $commit，内核 $kernelCommit）"
}
finally { Pop-Location }