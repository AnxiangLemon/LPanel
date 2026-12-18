#!/bin/sh
# 构建 LPanel：先构建网页，再编译 Linux 和 Windows 两个版本到 build 目录。
# 用法：sh scripts/build.sh [版本号]
# 设置 ARM64=1 会多编译一个 build/LPanel-arm64，给 ARM 架构的 Linux 服务器用。
set -e
cd "$(dirname "$0")/.."
VERSION=${1:-dev-$(date +%Y%m%d-%H%M)}
(cd web && { [ -d node_modules ] || npm ci; } && npm run build)
mkdir -p build
FLAGS="-s -w -X main.version=$VERSION"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$FLAGS" -o build/LPanel .
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$FLAGS" -o build/LPanel.exe .
OUT="build/LPanel build/LPanel.exe"
if [ "$ARM64" = 1 ]; then
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$FLAGS" -o build/LPanel-arm64 .
  OUT="$OUT build/LPanel-arm64"
fi
ls -lh $OUT
