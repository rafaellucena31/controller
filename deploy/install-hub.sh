#!/bin/bash
# Instala o controller-hub (o que corre o Codex e/ou o Claude Code para o
# COMPILOT) num Mac, para o utilizador atual. Fica como LaunchAgent: arranca ao
# iniciar sessão e volta a arrancar se cair. Não usar sudo nem correr por SSH: precisa da sessão
# gráfica (é nela que o Claude Code tem o login, no Keychain).
#
# Antes de correr:
#   1. Codex CLI e/ou Claude Code, instalados e com sessão iniciada neste
#      utilizador. Basta um. Se instalar o outro mais tarde, corra outra vez.
#   2. Ao lado deste script:
#        relay-token.txt     token do relay
#        link-password.txt   password do link (a mesma das Definições do COMPILOT)
#
# Uso:
#   bash install-hub.sh wss://relay.exemplo:8443
#
# Modo local (por omissão): o hub aceita também ligações diretas da rede local
# em LISTEN (0.0.0.0:5600) e anuncia o nome MDNS_NAME (localhost.local), para
# os COMPILOT da mesma rede ligarem a localhost.local:5600. Só pelo relay:
#   LISTEN= bash install-hub.sh wss://...
# Sem o nome: MDNS_NAME= bash install-hub.sh wss://...
#
# ATENÇÃO: não ter dois hubs ligados ao mesmo tempo no mesmo relay e na mesma
# sala: os pedidos iriam ora para um, ora para o outro. Pare o outro primeiro,
# ou use outra sala com ROOM=nome.
#
# As opções por omissão dão ao Codex e ao Claude acesso total a este Mac (e ao
# Claude, aos conectores da conta). Para o Codex só ler:
#   HUB_OPTIONS="--codex" bash install-hub.sh wss://...
#
# Desinstalar:
#   launchctl bootout gui/$(id -u)/controller-hub
#   rm ~/Library/LaunchAgents/controller-hub.plist
set -euo pipefail

RELAY="${1:-}"
ROOM="${ROOM:-compilot}"
HUB_OPTIONS="${HUB_OPTIONS---claude-tools default --codex --artifacts --connectors --tunnel}"
LISTEN="${LISTEN-0.0.0.0:5600}"
MDNS_NAME="${MDNS_NAME-localhost.local}"
LABEL="controller-hub"
DIR="$HOME/.controller-hub"
AGENTS="$HOME/Library/LaunchAgents"
PLIST="$AGENTS/$LABEL.plist"
LOG="$DIR/hub.log"
SRC="$(cd "$(dirname "$0")" && pwd)"

die() { echo "ERRO: $*" >&2; exit 1; }

[ "$(uname -s)" = "Darwin" ] || die "este script é para macOS."
[ "$(id -u)" -ne 0 ] || die "corra sem sudo, com o utilizador que tem sessão iniciada no Codex ou no Claude Code."
case "$RELAY" in wss://?*|ws://?*) ;; *) die "indique o relay: bash install-hub.sh wss://relay.exemplo" ;; esac
[[ "$ROOM" =~ ^[A-Za-z0-9._-]{1,64}$ ]] || die "sala inválida: $ROOM"
LOCAL_ARGS=()
if [ -n "$LISTEN" ]; then
  [[ "$LISTEN" =~ ^[^[:space:]:]*:[0-9]{1,5}$ ]] || die "LISTEN inválido (ex.: 0.0.0.0:5600): $LISTEN"
  [ -z "$MDNS_NAME" ] || [[ "$MDNS_NAME" =~ ^[a-z0-9-]{1,63}\.local$ ]] || die "MDNS_NAME tem de ser uma palavra seguida de .local: $MDNS_NAME"
  [[ " $HUB_OPTIONS " == *" --listen "* ]] || LOCAL_ARGS+=(--listen "$LISTEN")
  [ -z "$MDNS_NAME" ] || [[ " $HUB_OPTIONS " == *" --mdns-name "* ]] || LOCAL_ARGS+=(--mdns-name "$MDNS_NAME")
fi

# Num Mac Apple Silicon, um terminal em Rosetta diz x86_64: perguntar ao sistema.
if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = "1" ]; then ARCH=arm64; else ARCH=amd64; fi
BIN="$SRC/controller-hub-$ARCH"
[ -f "$BIN" ] || die "falta $BIN"

for f in relay-token.txt link-password.txt; do
  [ -s "$SRC/$f" ] || [ -s "$DIR/$f" ] || die "falta o ficheiro $f ao lado deste script."
done

# O launchd dá um PATH mínimo: guardar o das ferramentas que o hub lança.
CLAUDE="$(command -v claude || true)"
CODEX="$(command -v codex || true)"
if [ -z "$CODEX" ]; then
  # O hub também encontra o Codex que vem na extensão do VS Code ou do Cursor.
  for f in "$HOME"/.vscode/extensions/openai.chatgpt-*/bin/*/codex \
           "$HOME"/.vscode-insiders/extensions/openai.chatgpt-*/bin/*/codex \
           "$HOME"/.cursor/extensions/openai.chatgpt-*/bin/*/codex; do
    if [ -f "$f" ]; then CODEX="$f"; fi
  done
fi
[ -n "$CODEX$CLAUDE" ] || die "não encontrei o 'codex' nem o 'claude'. Instale um deles e inicie sessão."
echo "Codex:       ${CODEX:-não encontrado}"
echo "Claude Code: ${CLAUDE:-não encontrado (só haverá conversas com o Codex)}"
SVC_PATH=""
for t in claude codex node git; do
  p="$(command -v "$t" || true)"
  if [ -n "$p" ]; then SVC_PATH="$SVC_PATH$(dirname "$p"):"; fi
done
SVC_PATH="${SVC_PATH}$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

echo "1) A copiar para $DIR ($ARCH)..."
mkdir -p "$DIR" "$AGENTS"
chmod 700 "$DIR"
cp "$BIN" "$DIR/controller-hub.new"
chmod 755 "$DIR/controller-hub.new"
xattr -d com.apple.quarantine "$DIR/controller-hub.new" 2>/dev/null || true
"$DIR/controller-hub.new" --version || die "o executável não arranca neste Mac."
for f in relay-token.txt link-password.txt; do
  if [ -s "$SRC/$f" ]; then (umask 077; cat "$SRC/$f" > "$DIR/$f"); fi
  chmod 600 "$DIR/$f"
done

echo "2) A criar $PLIST ..."
xml() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }
arg() { printf '    <string>%s</string>\n' "$(xml "$1")"; }
{
  cat <<HEAD
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
HEAD
  arg "$DIR/controller-hub"
  for o in $HUB_OPTIONS; do arg "$o"; done
  for o in ${LOCAL_ARGS[@]+"${LOCAL_ARGS[@]}"}; do arg "$o"; done
  arg --relay;            arg "$RELAY"
  arg --relay-room;       arg "$ROOM"
  arg --relay-token-file; arg "$DIR/relay-token.txt"
  arg --password-file;    arg "$DIR/link-password.txt"
  arg --log;              arg "$LOG"
  cat <<TAIL
  </array>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>$(xml "$SVC_PATH")</string></dict>
  <key>WorkingDirectory</key><string>$(xml "$HOME")</string>
  <key>StandardErrorPath</key><string>$(xml "$DIR/hub.err.log")</string>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
</dict>
</plist>
TAIL
} > "$PLIST.new"
plutil -lint "$PLIST.new" >/dev/null || die "plist inválido: $PLIST.new"

echo "3) A arrancar..."
DOMAIN="gui/$(id -u)"
launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
mv "$DIR/controller-hub.new" "$DIR/controller-hub"
mv "$PLIST.new" "$PLIST"
# O bootout pode demorar um pouco a libertar o nome: tentar algumas vezes.
ok=
for _ in 1 2 3 4 5; do
  if launchctl bootstrap "$DOMAIN" "$PLIST" 2>/dev/null; then ok=1; break; fi
  sleep 2
done
[ -n "$ok" ] || die "o launchd recusou o serviço. Corra num Terminal da sessão gráfica: launchctl bootstrap $DOMAIN $PLIST"
sleep 4
STATE="$(launchctl print "$DOMAIN/$LABEL" 2>/dev/null || true)"
if [[ "$STATE" == *"state = running"* ]]; then
  echo "Hub a correr. Últimas linhas de $LOG:"
else
  echo "O hub não ficou a correr. Ver $LOG e $DIR/hub.err.log:"
fi
tail -n 8 "$LOG" 2>/dev/null || true
echo
echo "Apague o relay-token.txt e o link-password.txt de $SRC: já estão em $DIR."
if [ -n "$LISTEN" ]; then
  echo "Modo local: nos COMPILOT desta rede, Definições → Ligação ao hub → Direta (rede local) → ${MDNS_NAME:-<IP deste Mac>}:${LISTEN##*:}"
  echo "Se o macOS perguntar se o controller-hub pode aceitar ligações, responder Permitir."
fi
echo "Com o Mac em repouso o hub não responde: nas Definições, impeça o repouso automático."
