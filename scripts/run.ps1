# 前台启动 Designer（Ctrl+C 退出）。
# 地址默认取 run\config.json；要临时改监听就显式传 -Admin / -Listen，例如：
#   pwsh -File scripts\run.ps1 -Admin 192.168.1.10:8500 -Listen 192.168.1.10:8501
param(
  [string]$Admin = '',
  [string]$Listen = '',
  [switch]$Open
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot

$exe = Join-Path $root 'bin\designer.exe'
if (-not (Test-Path $exe)) { throw "还没构建：先跑 scripts\build.ps1" }

# 不传就交给配置：脚本不该把用户改过的监听地址又按回 127.0.0.1。
$argv = @()
if ($Admin) { $argv += @('-admin', $Admin) }
if ($Listen) { $argv += @('-listen', $Listen) }
if ($Open) { $argv += '-open' }
& $exe @argv