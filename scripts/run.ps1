# 前台启动 Designer（Ctrl+C 退出）。实例根为 run\，页面在 http://127.0.0.1:8500/p/designer
param(
  [int]$Admin = 8500,
  [int]$Listen = 8501,
  [switch]$Open
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot

$exe = Join-Path $root 'bin\designer.exe'
if (-not (Test-Path $exe)) { throw "还没构建：先跑 scripts\build.ps1" }

$args = @('-admin', "127.0.0.1:$Admin", '-listen', "127.0.0.1:$Listen")
if ($Open) { $args += '-open' }
& $exe @args