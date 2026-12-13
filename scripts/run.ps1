# 前台启动 Designer（Ctrl+C 退出）。
# 监听地址只由 run\config.json 的 admin_listen 决定；要换地址就改那份配置。
param(
  [switch]$Open
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot

$exe = Join-Path $root 'bin\designer.exe'
if (-not (Test-Path $exe)) { throw "还没构建：先跑 scripts\build.ps1" }

$argv = @()
if ($Open) { $argv += '-open' }
& $exe @argv