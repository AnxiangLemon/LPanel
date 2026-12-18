# 构建 LPanel：先构建网页，再编译 Windows 和 Linux 两个版本到 build 目录。
# 用法：powershell -ExecutionPolicy Bypass -File scripts\build.ps1 [-Version 0.0.1] [-Arm64]
# 加 -Arm64 会多编译一个 build\LPanel-arm64，给 ARM 架构的 Linux 服务器用。
param([string]$Version = "", [switch]$Arm64)
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
if (-not $Version) { $Version = "dev-" + (Get-Date -Format "yyyyMMdd-HHmm") }

Push-Location web
if (-not (Test-Path node_modules)) { npm ci; if ($LASTEXITCODE) { exit 1 } }
npm run build; if ($LASTEXITCODE) { exit 1 }
Pop-Location

$env:CGO_ENABLED = "0"
$flags = "-s -w -X main.version=$Version"
New-Item -ItemType Directory -Force build | Out-Null
$env:GOOS = "windows"; $env:GOARCH = "amd64"
go build -trimpath -ldflags $flags -o build\LPanel.exe .; if ($LASTEXITCODE) { exit 1 }
$env:GOOS = "linux"; $env:GOARCH = "amd64"
go build -trimpath -ldflags $flags -o build\LPanel .; if ($LASTEXITCODE) { exit 1 }
$out = @("build\LPanel.exe", "build\LPanel")
if ($Arm64) {
    $env:GOARCH = "arm64"
    go build -trimpath -ldflags $flags -o build\LPanel-arm64 .; if ($LASTEXITCODE) { exit 1 }
    $out += "build\LPanel-arm64"
}
Remove-Item Env:GOOS, Env:GOARCH
Get-Item $out | Format-Table Name, @{n="MB";e={[math]::Round($_.Length/1MB,1)}}
