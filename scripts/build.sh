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
# A página dos links de coworking vai dentro do relay; sem o Node fica a que houver.
if command -v npm >/dev/null && [ -d app/node_modules ]; then
  npm --prefix app run -s cowork
  echo "ok  internal/relay/web"
else
  echo "aviso: sem npm ou sem app/node_modules, a página de coworking não foi compilada" >&2
fi
# O relay corre numa máquina Linux com endereço público; o .exe serve para testes locais.
build linux   bin/linux/controller-relay        ./cmd/controller-relay  "-s -w"
build windows bin/windows/controller-relay.exe  ./cmd/controller-relay  "-s -w"
# COMPILOT: o hub corre na máquina onde está o Claude Code; o agent corre ao lado da interface.
build windows bin/windows/controller-hub.exe    ./cmd/controller-hub    "-s -w"
build windows bin/windows/controller-agent.exe  ./cmd/controller-agent  "-s -w"
build linux   bin/linux/controller-hub          ./cmd/controller-hub    "-s -w"
build linux   bin/linux/controller-agent        ./cmd/controller-agent  "-s -w"
