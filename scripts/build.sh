#!/usr/bin/env bash
# Compila os binários para Windows e Linux (WSL) em bin/.
# Uso: ./scripts/build.sh
set -euo pipefail
cd "$(dirname "$0")/.."

export CGO_ENABLED=0

build() {
  GOOS=$1 GOARCH=amd64 go build -trimpath -ldflags "$4" -o "$2" "$3"
  echo "ok  $2"
}

# -H=windowsgui: o servidor não abre janela de consola, vive no tray.
build windows bin/windows/controller-server.exe ./cmd/controller-server "-s -w -H=windowsgui"
build windows bin/windows/controller-client.exe ./cmd/controller-client "-s -w"
build linux   bin/linux/controller-server       ./cmd/controller-server "-s -w"
build linux   bin/linux/controller-client       ./cmd/controller-client "-s -w"
