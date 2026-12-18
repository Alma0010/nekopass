#!/usr/bin/env bash
# Nekopass native systemd installer. No containers and no remote shell evaluation.
set -Eeuo pipefail
umask 077

# Release packaging embeds these companions; repository runs use the sibling files.
write_manager_payload() { return 1; }
# PACKAGED_MANAGER
write_updater_payload() { return 1; }
# PACKAGED_UPDATER
write_uninstaller_payload() { return 1; }
# PACKAGED_UNINSTALLER

SERVER=''; TOKEN=''; TOKEN_FILE=''; PANEL_URL=''; INSTALL_TOKEN=''
DOWNLOAD_BASE='https://github.com/Alma0010/nekopass/releases/download'
VERSION='v0.26.1'; ARCH='auto'; BINARY_URL=''; BINARY_SHA256=''
SERVICE='nekopass-agent'
WEBSSH=1; NO_START=0; DRY_RUN=0; WORK=''; CHANGED=0; WAS_ACTIVE=0; WAS_ENABLED=0; STATE_BACKUP=''; RESET_STATE=0
usage() {
 cat <<'HELP'
Nekopass Agent installer (Linux + systemd, run as root)

Direct mode:
  bash install-agent.sh -s https://panel.example.com:9443 -t NODE_TOKEN \
    -d https://github.com/Alma0010/nekopass/releases/download -v v0.25.0

Legacy installation credential (compatibility only):
  bash install-agent.sh -p https://panel.example.com -i INSTALL_TOKEN

  -s, --server URL             https://host:port for public TLS; http://host:port for test h2c
  -t, --token TOKEN            Node token, never a global management API key
      --token-file PATH       Read node token from a file
  -p, --panel-url URL          Legacy install-token API root; unused with --server/--token
  -i, --install-token TOKEN    One-time node-specific installation credential
  -d, --download-base URL      HTTPS release directory
  -v, --version VERSION        Release directory name; default v0.25.0
  -a, --arch ARCH              auto, amd64 or arm64
      --binary-url URL        Override architecture binary download URL
      --sha256 HEX            Pin a trusted digest for a custom build
      --service-name NAME     Default nekopass-agent; isolated suffix allowed
      --no-webssh             Skip SSH pairing
      --no-start              Install files only; do not enable/start the service
      --dry-run               Print non-secret plan; no downloads or changes
  -h, --help                  Show this help

New hosts install normally; existing services overwrite the binary and agent.env.
Supplied --server/--token values replace old connection settings.
No bandwidth/port/resource flags are needed:
those settings are delivered by the control panel.
The release installer also installs the service menu: nekopassctl
HELP
}
die() { printf '[nekopass] ERROR: %s\n' "$*" >&2; exit 1; }
install_shared_tool() {
 python3 - "$1" "$2" <<'NEKOPASS_INSTALL_TOOL'
import fcntl
import os
import subprocess
import sys

source, target = sys.argv[1:]
directory = os.open(os.path.dirname(target), os.O_RDONLY | os.O_DIRECTORY)
try:
    fcntl.flock(directory, fcntl.LOCK_EX)
    subprocess.run(['install', '-m', '755', source, target], check=True)
finally:
    os.close(directory)
NEKOPASS_INSTALL_TOOL
}
log() { printf '[nekopass] %s\n' "$*"; }
need_value() { [[ $# -ge 2 && -n "$2" ]] || die "Missing value for $1"; }
while (($#)); do
 case "$1" in
  -h|--help) usage; exit 0;;
  -s|--server) need_value "$@"; SERVER=$2; shift 2;;
  -t|--token) need_value "$@"; TOKEN=$2; shift 2;;
  --token-file) need_value "$@"; TOKEN_FILE=$2; shift 2;;
  -p|--panel-url) need_value "$@"; PANEL_URL=${2%/}; shift 2;;
  -i|--install-token) need_value "$@"; INSTALL_TOKEN=$2; shift 2;;
  -d|--download-base) need_value "$@"; DOWNLOAD_BASE=${2%/}; shift 2;;
  -v|--version) need_value "$@"; VERSION=$2; shift 2;;
  -a|--arch) need_value "$@"; ARCH=$2; shift 2;;
  --sha256) need_value "$@"; BINARY_SHA256=$2; shift 2;;
  --binary-url) need_value "$@"; BINARY_URL=$2; shift 2;;
  --service-name) need_value "$@"; SERVICE=$2; shift 2;;
  --upgrade) shift;; # Compatibility with old copied commands; installation is automatic.
  --no-webssh) WEBSSH=0; shift;;
  --no-start) NO_START=1; shift;;
  --dry-run) DRY_RUN=1; shift;;
  *) die "Unknown option: $1 (use --help)";;
 esac
done
[[ "$SERVICE" =~ ^nekopass-agent(-[a-z0-9]{1,16})?$ ]] || die 'Invalid service name'
[[ "$VERSION" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ && "$VERSION" != *..* ]] || die 'Invalid version'
case "$(uname -m)" in x86_64|amd64) MACHINE=amd64;; aarch64|arm64) MACHINE=arm64;; *) die 'Only Linux amd64/arm64 are supported';; esac
[[ "$(uname -s)" == Linux ]] || die 'Linux is required'
[[ "$ARCH" != auto ]] || ARCH=$MACHINE
[[ "$ARCH" == "$MACHINE" ]] || die 'Selected architecture does not match this machine'
if ((DRY_RUN)); then
 log "Dry run: architecture=$ARCH service=$SERVICE version=$VERSION"
 if [[ -n "$INSTALL_TOKEN" ]]; then log 'Configuration would be redeemed from the panel; no credential consumed.'; else log 'Direct installation; secrets are not displayed.'; fi
 exit 0
fi
[[ $(id -u) -eq 0 ]] || die 'Run this script as root'
command -v systemctl >/dev/null && [[ -d /run/systemd/system ]] || die 'A running systemd host is required'
if ! command -v curl >/dev/null || ! command -v python3 >/dev/null; then
 log 'Installing curl, CA certificates, Python 3 and core utilities'
 if command -v apt-get >/dev/null; then export DEBIAN_FRONTEND=noninteractive; apt-get update; apt-get install -y curl ca-certificates python3 coreutils
 elif command -v dnf >/dev/null; then dnf install -y curl ca-certificates python3 coreutils
 elif command -v yum >/dev/null; then yum install -y curl ca-certificates python3 coreutils
 else die 'Install curl, ca-certificates, python3 and coreutils first'; fi
fi
if [[ "$SERVICE" == nekopass-agent ]]; then
 BIN=/opt/nekopass/bin/nekopass-agent; CONFIG_DIR=/etc/nekopass
else
 BIN="/opt/$SERVICE/bin/nekopass-agent"; CONFIG_DIR="/etc/$SERVICE"
fi
ENV_FILE="$CONFIG_DIR/agent.env"; STATE_DIR="/var/lib/$SERVICE"; UNIT="/etc/systemd/system/$SERVICE.service"
UNINSTALLER="$(dirname "$BIN")/nekopass-agent-uninstall"
UNINSTALL_UNIT="/etc/systemd/system/$SERVICE-uninstall.service"
UNINSTALL_PATH="/etc/systemd/system/$SERVICE-uninstall.path"
UNINSTALL_EXEC="ExecStart=$UNINSTALLER --service-name $SERVICE --request"
for target in "$(dirname "$BIN")" "$CONFIG_DIR" "$STATE_DIR" /etc/systemd/system; do
 [[ "$(realpath -m "$target")" == "$target" ]] || die "Refusing symlinked installation directory: $target"
done
for target in "$BIN" "$ENV_FILE" "$UNIT" "$UNINSTALLER" "$UNINSTALL_UNIT" "$UNINSTALL_PATH" "$(dirname "$BIN")/nekopass-agent-update-source.json"; do [[ ! -L "$target" ]] || die "Refusing symlink: $target"; done
if [[ "$SERVICE" == nekopass-agent-uninstall && -e /etc/systemd/system/nekopass-agent-uninstall.path ]]; then
 die 'Service name conflicts with the default Agent uninstall helper'
fi
if [[ -e "$UNINSTALL_UNIT" ]] && ! grep -Fxq -- "$UNINSTALL_EXEC" "$UNINSTALL_UNIT"; then
 die "Existing unit conflicts with the Agent uninstall helper: $UNINSTALL_UNIT"
fi
if [[ -e "$UNINSTALL_PATH" ]] && ! grep -Fxq -- "PathExists=$STATE_DIR/uninstall-request.json" "$UNINSTALL_PATH"; then
 die "Existing unit conflicts with the Agent uninstall watcher: $UNINSTALL_PATH"
fi
WORK=$(mktemp -d /tmp/nekopass-install.XXXXXXXX)
[[ "$WORK" == /tmp/nekopass-install.* ]] || die 'Invalid temporary directory'
MANAGER_SOURCE="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/nekopassctl.sh"
UPDATER_SOURCE="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/nekopass-update.py"
UNINSTALLER_SOURCE="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/uninstall-agent.sh"
cleanup() {
 local status=$?
 trap - EXIT
 if ((status != 0 && CHANGED)); then
  log 'Installation failed; stopping the service'
  systemctl stop "$SERVICE" >/dev/null 2>&1 || true
  systemctl stop "$SERVICE-uninstall.path" >/dev/null 2>&1 || true
  if [[ ! -f "$WORK/backup-env" ]]; then
   # The Agent may already have registered its durable identity. Keep its
   # credentials alongside that state so a fresh command can safely retry.
   systemctl disable "$SERVICE" >/dev/null 2>&1 || true
   systemctl disable "$SERVICE-uninstall.path" >/dev/null 2>&1 || true
   log "New installation files retained at $CONFIG_DIR; retry without deleting state."
   rm -rf -- "$WORK"
   exit "$status"
  fi
  if [[ -n "$STATE_BACKUP" && -f "$STATE_BACKUP" ]]; then
   if [[ -f "$STATE_DIR/state.db" ]]; then
    mv -- "$STATE_DIR/state.db" "$STATE_DIR/state.db.failed-install-$(date +%Y%m%d%H%M%S)-$$"
   fi
   mv -- "$STATE_BACKUP" "$STATE_DIR/state.db"
  fi
  log 'Restoring previous installation files'
  for key in binary env unit uninstaller uninstall-unit uninstall-path; do
   case "$key" in binary) dest=$BIN;; env) dest=$ENV_FILE;; unit) dest=$UNIT;;
    uninstaller) dest=$UNINSTALLER;; uninstall-unit) dest=$UNINSTALL_UNIT;; uninstall-path) dest=$UNINSTALL_PATH;; esac
   if [[ -f "$WORK/backup-$key" ]]; then cp -p "$WORK/backup-$key" "$dest"; else rm -f -- "$dest"; fi
  done
  systemctl daemon-reload >/dev/null 2>&1 || true
  if ((WAS_UNINSTALL_ENABLED)); then systemctl enable "$SERVICE-uninstall.path" >/dev/null 2>&1 || true
  else systemctl disable "$SERVICE-uninstall.path" >/dev/null 2>&1 || true; fi
  if ((WAS_UNINSTALL_ACTIVE)); then systemctl start "$SERVICE-uninstall.path" >/dev/null 2>&1 || true; fi
  if ((WAS_ENABLED)); then systemctl enable "$SERVICE" >/dev/null 2>&1 || true; else systemctl disable "$SERVICE" >/dev/null 2>&1 || true; fi
  if ((WAS_ACTIVE)); then systemctl start "$SERVICE" >/dev/null 2>&1 || true; fi
 fi
 rm -rf -- "$WORK"
 exit "$status"
}
trap cleanup EXIT
if ! write_updater_payload > "$WORK/nekopass-update"; then
 [[ -f "$UPDATER_SOURCE" ]] || die 'Use the GitHub release installer (updater payload missing)'
 tr -d '\r' < "$UPDATER_SOURCE" > "$WORK/nekopass-update"
fi
if ! write_manager_payload > "$WORK/nekopassctl"; then
 if [[ -f "$MANAGER_SOURCE" ]]; then
  tr -d '\r' < "$MANAGER_SOURCE" > "$WORK/nekopassctl"
 else
  rm -f "$WORK/nekopassctl"
  log 'CLI companion missing. Use the packaged installer to install nekopassctl automatically.'
 fi
fi
if ! write_uninstaller_payload > "$WORK/nekopass-agent-uninstall"; then
 [[ -f "$UNINSTALLER_SOURCE" ]] || die 'Use the GitHub release installer (uninstaller payload missing)'
 tr -d '\r' < "$UNINSTALLER_SOURCE" > "$WORK/nekopass-agent-uninstall"
fi
bash -n "$WORK/nekopass-agent-uninstall"
read_env() {
 python3 - "$ENV_FILE" "$1" <<'PY'
import pathlib,sys
p=pathlib.Path(sys.argv[1])
if p.exists():
 for line in p.read_text().splitlines():
  if line.startswith(sys.argv[2]+'='):
   value=line.split('=',1)[1].strip()
   if len(value)>1 and value[0]==value[-1] and value[0] in "\"'":value=value[1:-1]
   print(value,end='');break
PY
}
OLD_TOKEN=$(read_env NEKOPASS_NODE_TOKEN); OLD_SERVER=$(read_env NEKOPASS_SERVER)
if [[ -n "$TOKEN_FILE" ]]; then [[ -f "$TOKEN_FILE" ]] || die 'Token file missing'; TOKEN=$(cat "$TOKEN_FILE"); fi
[[ -n "$TOKEN" ]] || TOKEN=$OLD_TOKEN
[[ -n "$SERVER" ]] || SERVER=$OLD_SERVER
check_url() { python3 - "$1" <<'PY'
import sys,urllib.parse
u=urllib.parse.urlsplit(sys.argv[1])
if u.scheme!='https' or not u.hostname or u.username or u.password or u.fragment or any(c in sys.argv[1] for c in '\r\n\0'):sys.exit('HTTPS URL required')
PY
}
fetch() { check_url "$1"; curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 15 --max-time 300 --retry 3 "$1" -o "$2"; }
if [[ -n "$PANEL_URL" ]]; then check_url "${PANEL_URL/#http:\/\//https:\/\/}"; fi
if [[ -n "$INSTALL_TOKEN" ]]; then
 [[ -n "$PANEL_URL" ]] || die '--panel-url is required with --install-token'
 check_url "${PANEL_URL/#http:\/\//https:\/\/}"; [[ "$INSTALL_TOKEN" =~ ^[a-fA-F0-9]{64}$ ]] || die 'Invalid install token'
 if [[ -n "$TOKEN" ]]; then [[ "$TOKEN" =~ ^[A-Za-z0-9_-]{8,128}$ ]] || die 'Invalid existing node token'; fi
 printf 'header = "Authorization: Bearer %s"\n' "$INSTALL_TOKEN" > "$WORK/auth.conf"
 printf '%s' "$TOKEN" > "$WORK/token"
 python3 - "$WORK/token" "$WORK/request.json" <<'PY'
import json,pathlib,sys
pathlib.Path(sys.argv[2]).write_text(json.dumps({'current_token':pathlib.Path(sys.argv[1]).read_text()}))
PY
 log 'Redeeming node-specific installation credential'
 code=$(curl --silent --show-error --proto '=http,https' --tlsv1.2 --connect-timeout 15 --max-time 30 --config "$WORK/auth.conf" -H 'Content-Type: application/json' --data-binary "@$WORK/request.json" "$PANEL_URL/api/v1/node-install/redeem" -o "$WORK/bootstrap.json" -w '%{http_code}')
 if [[ "$code" != 200 ]]; then python3 - "$WORK/bootstrap.json" <<'PY'
import json,sys
try:print('[nekopass] '+str(json.load(open(sys.argv[1])).get('error','Installation credential rejected')),file=sys.stderr)
except Exception:print('[nekopass] Panel rejected installation',file=sys.stderr)
PY
  exit 1
 fi
 python3 - "$WORK/bootstrap.json" "$WORK" "$ARCH" <<'PY'
import json,pathlib,sys
v=json.load(open(sys.argv[1]));root=pathlib.Path(sys.argv[2]);arch=sys.argv[3]
for key in ['server','token','version','download_base']:
 value=v.get(key,'')
 if not isinstance(value,str) or any(c in value for c in '\r\n\0'):raise ValueError('Invalid bootstrap field')
 (root/key).write_text(value)

PY
 SERVER=$(cat "$WORK/server"); TOKEN=$(cat "$WORK/token"); VERSION=$(cat "$WORK/version"); DOWNLOAD_BASE=$(cat "$WORK/download_base")

fi
[[ "$TOKEN" =~ ^[A-Za-z0-9_-]{8,128}$ ]] || die 'A valid node token is required'
python3 - "$SERVER" <<'PY'
import re,sys,urllib.parse
raw=sys.argv[1]
if any(c in raw for c in '\r\n\0'):sys.exit('Invalid server endpoint')
v=urllib.parse.urlsplit(raw if '://' in raw else '//'+raw)
try:port=v.port
except ValueError:sys.exit('Invalid server port')
if v.scheme not in ('','http','https') or not v.hostname or not port or not 1<=port<=65535 or v.path not in ('','/') or v.query or v.fragment or v.username or v.password:sys.exit('Use https://host:port or http://host:port')
PY
[[ "$VERSION" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ && "$VERSION" != *..* ]] || die 'Invalid release version'
if [[ -z "$BINARY_URL" ]]; then
 [[ -n "$DOWNLOAD_BASE" ]] || die 'Configure --download-base or the panel download settings'
 check_url "$DOWNLOAD_BASE"
 [[ "$DOWNLOAD_BASE" != *YOUR-OSS.example.com* ]] || die 'Configure a real download URL via --download-base or panel settings'
fi
# A different key/controller must not use cached policies or accounting from
# the previous connection. Archive its state and let the controller restore it.
if [[ -f "$STATE_DIR/state.db" ]]; then
 if [[ -z "$OLD_TOKEN" || "$TOKEN" != "$OLD_TOKEN" ]]; then RESET_STATE=1
 elif [[ "$SERVER" != "$OLD_SERVER" ]]; then
  if ! python3 - "$OLD_SERVER" "$SERVER" <<'PY_COMPARE_ENDPOINTS'
import sys,urllib.parse
def authority(raw):
 u=urllib.parse.urlsplit(raw if '://' in raw else '//'+raw)
 return (u.hostname,u.port)
sys.exit(0 if authority(sys.argv[1])==authority(sys.argv[2]) else 1)
PY_COMPARE_ENDPOINTS
  then RESET_STATE=1; fi
 fi
fi
FILE="nekopass-agent-linux-$ARCH"
if [[ -z "$BINARY_URL" ]]; then
 if [[ "$VERSION" == latest && ( "$DOWNLOAD_BASE" == https://github.com/*/releases/download || "$DOWNLOAD_BASE" == https://*/https://github.com/*/releases/download ) ]]; then
  BINARY_URL="${DOWNLOAD_BASE%/releases/download}/releases/latest/download/$FILE"
 else BINARY_URL="$DOWNLOAD_BASE/$VERSION/$FILE"; fi
fi

log "Downloading Agent $VERSION for linux/$ARCH"
fetch "$BINARY_URL" "$WORK/agent"
if [[ -n "$BINARY_SHA256" ]]; then
 [[ "$BINARY_SHA256" =~ ^[a-fA-F0-9]{64}$ ]] || die 'Invalid SHA-256'
 printf '%s  %s\n' "$BINARY_SHA256" "$WORK/agent" | sha256sum --check --status || die 'Agent SHA-256 mismatch'
else
 python3 "$WORK/nekopass-update" --verify-asset "$WORK/agent" "$VERSION" "$FILE" || die 'Cannot verify Agent. Check GitHub API access and the download source.'
fi
chmod 700 "$WORK/agent"
"$WORK/agent" -version > "$WORK/version-check" || die 'Downloaded binary cannot run on this machine'
grep -q '^nekopass-agent ' "$WORK/version-check" || die 'Unexpected agent binary'
REPORTED_VERSION=$(awk '{print $2}' "$WORK/version-check")
[[ "$REPORTED_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die 'Unexpected release version'
[[ "$VERSION" == latest || "$VERSION" == "$REPORTED_VERSION" ]] || die 'Downloaded binary version mismatch'
VERSION=$REPORTED_VERSION
AGENT_RUNTIME_ARGS="-state $STATE_DIR/state.db"
if "$WORK/agent" -h 2>&1 | grep -q -- '-runtime-dir'; then
 AGENT_RUNTIME_ARGS="-runtime-dir $STATE_DIR"
 RESET_STATE=0
fi
id -u "$SERVICE" >/dev/null 2>&1 || useradd --system --user-group --home-dir /nonexistent --shell /usr/sbin/nologin "$SERVICE"
install -d -o root -g root -m 755 "$(dirname "$BIN")" "$CONFIG_DIR"
for key in binary env unit uninstaller uninstall-unit uninstall-path; do
 case "$key" in binary) src=$BIN;; env) src=$ENV_FILE;; unit) src=$UNIT;;
  uninstaller) src=$UNINSTALLER;; uninstall-unit) src=$UNINSTALL_UNIT;; uninstall-path) src=$UNINSTALL_PATH;; esac
 [[ ! -f "$src" ]] || cp -p "$src" "$WORK/backup-$key"
done
if systemctl is-active --quiet "$SERVICE"; then WAS_ACTIVE=1; fi
if systemctl is-enabled --quiet "$SERVICE" 2>/dev/null; then WAS_ENABLED=1; fi
WAS_UNINSTALL_ACTIVE=0; WAS_UNINSTALL_ENABLED=0
if systemctl is-enabled --quiet "$SERVICE-uninstall.path" 2>/dev/null; then WAS_UNINSTALL_ENABLED=1; fi
if systemctl is-active --quiet "$SERVICE-uninstall.path"; then
 WAS_UNINSTALL_ACTIVE=1
 systemctl stop "$SERVICE-uninstall.path"
fi
if systemctl is-active --quiet "$SERVICE-uninstall.service"; then
 if ((WAS_UNINSTALL_ACTIVE)); then systemctl start "$SERVICE-uninstall.path"; fi
 die 'The Agent uninstall helper is running; wait for it to finish before installing'
fi
CHANGED=1
systemctl stop "$SERVICE" 2>/dev/null || true
if ((RESET_STATE)); then
 STATE_BACKUP="$STATE_DIR/state.db.before-reconfigure-$(date +%Y%m%d%H%M%S)-$$"
 mv -- "$STATE_DIR/state.db" "$STATE_BACKUP"
 log 'Connection settings changed; previous accounting state archived for recovery.'
fi
install -m 755 "$WORK/agent" "$BIN"
printf 'NEKOPASS_SERVER=%s\nNEKOPASS_NODE_TOKEN=%s\n' "$SERVER" "$TOKEN" > "$WORK/agent.env"
pair_webssh() {
 local port key
 [[ "$SERVER" == https://* ]] || return 1
 port=$(sshd -T -C user=root,addr=127.0.0.1,host=localhost | awk '$1=="port"&&!p {p=$2} END{print p}') || return 1
 [[ "$port" =~ ^[0-9]{1,5}$ ]] || return 1
 key=$(NEKOPASS_WEBSSH_PORT="$port" NEKOPASS_NODE_TOKEN="$TOKEN" "$BIN" --server "$SERVER" --pair-webssh) || return 1
 python3 -I - "$SERVICE" "$key" "$port" <<'PY_WEBSSH' || return 1
import base64,fcntl,os,pathlib,re,subprocess,sys,tempfile
from pathlib import Path
service,key,port=sys.argv[1:]
assert re.fullmatch(r'nekopass-agent(?:-[a-z0-9]{1,16})?',service)
if not re.fullmatch(r'ssh-ed25519 [A-Za-z0-9+/]{68}',key):raise ValueError('Invalid SSH key')
assert base64.b64decode(key.split()[1])[:19]==b'\0\0\0\x0bssh-ed25519\0\0\0\x20'
def run(*args):
 return subprocess.check_output(args,text=True,stderr=subprocess.DEVNULL)
def config(addr):
 return run('sshd','-T','-C','user=root,addr='+addr+',host=localhost')
def replace(p,data,mode):
 with tempfile.NamedTemporaryFile(dir=p.parent,delete=False) as f:
  os.fchmod(f.fileno(),mode)
  f.write(data)
 os.replace(f.name,p)
def check(p):
 st=p.lstat()
 assert not p.is_symlink() and st.st_uid==0 and not st.st_mode&0o022
lock=os.open('/run/nekopass-webssh.lock',os.O_CREAT|os.O_NOFOLLOW|os.O_RDWR,0o600)
fcntl.flock(lock,fcntl.LOCK_EX)
ip='127.0.0.1'
cfg=config(ip)
assert 'permitrootlogin no\n' not in cfg and 'permitrootlogin forced-commands-only' not in cfg
assert str(int(port))==port and 0<int(port)<65536
home=Path('/root/.ssh')
home.mkdir(mode=0o700,exist_ok=True)
check(home)
special='authorizedkeysfile /etc/ssh/nekopass-webssh.keys'
enable='pubkeyauthentication no\n' in cfg
if enable or special in cfg:
 target=Path('/etc/ssh/nekopass-webssh.keys')
else:
 assert 'authorizedkeysfile .ssh/authorized_keys' in cfg.splitlines() or any(x.startswith('authorizedkeysfile .ssh/authorized_keys ') for x in cfg.splitlines())
 target=home/'authorized_keys'
if target.exists() or target.is_symlink():check(target)
old=target.read_bytes() if target.exists() else b''
tag=b' nekopass-webssh:'+service.encode()
entry=b'from="127.0.0.1",restrict,pty '+key.encode()+tag+b'\n'
keep=b''.join(x for x in old.splitlines(keepends=True) if not (x.startswith(b'from="127.0.0.1",restrict,pty ssh-ed25519 ') and x.rstrip().endswith(tag)))
new=keep+(b'\n' if keep and not keep.endswith(b'\n') else b'')+entry
if new!=old:replace(target,new,0o600)
if enable:
 p=Path('/etc/ssh/sshd_config')
 check(p)
 before=p.read_bytes()
 extra=b'\n# Nekopass WebSSH loopback\nMatch User root Address 127.0.0.1\n    PubkeyAuthentication yes\n    AuthorizedKeysFile /etc/ssh/nekopass-webssh.keys\n'
 assert extra not in before
 outside=config('192.0.2.1')
 mode=p.stat().st_mode&0o777
 unit=next(u for u in ['ssh','sshd'] if subprocess.call(['systemctl','is-active','--quiet',u])==0)
 try:
  replace(p,before+extra,mode)
  run('sshd','-t')
  assert config('192.0.2.1')==outside and special in config(ip) and 'pubkeyauthentication yes\n' in config(ip)
  run('systemctl','reload',unit)
 except:
  replace(p,before,mode)
  replace(target,old,0o600)
  raise

PY_WEBSSH
 printf 'NEKOPASS_WEBSSH_PORT=%s\n' "$port" >> "$WORK/agent.env"
}
if ((WEBSSH)); then
 pair_webssh || log 'WebSSH pairing failed. Check HTTPS, host keys and local sshd. Forwarding installation will continue.'
fi
install -m 600 "$WORK/agent.env" "$ENV_FILE"
cat > "$WORK/agent.service" <<UNIT
[Unit]
Description=Nekopass TCP forwarding agent
After=network-online.target
Wants=network-online.target
ConditionPathExists=$ENV_FILE

[Service]
Type=simple
User=$SERVICE
Group=$SERVICE
EnvironmentFile=$ENV_FILE
Environment=NEKOPASS_AGENT_UNINSTALL_UNIT=$SERVICE-uninstall.path
ExecStart=$BIN $AGENT_RUNTIME_ARGS
Restart=on-failure
RestartSec=3
TimeoutStopSec=30
StateDirectory=$SERVICE
StateDirectoryMode=0700
UMask=0077
NoNewPrivileges=true
AmbientCapabilities=CAP_NET_BIND_SERVICE CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_BIND_SERVICE CAP_NET_RAW
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
install -m 644 "$WORK/agent.service" "$UNIT"
install_shared_tool "$WORK/nekopass-update" "$(dirname "$BIN")/nekopass-update"
python3 - "$DOWNLOAD_BASE" > "$WORK/update-source.json" <<'PY_UPDATE_SOURCE'
import json,sys
print(json.dumps({'download_base':sys.argv[1]}))
PY_UPDATE_SOURCE
install -o root -g root -m 644 "$WORK/update-source.json" "$(dirname "$BIN")/nekopass-agent-update-source.json"
cat > "$WORK/update.service" <<UNIT
[Unit]
Description=Nekopass Agent release updater
[Service]
Type=oneshot
ExecStart=$(dirname "$BIN")/nekopass-update --service $SERVICE --request
TimeoutStartSec=600
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=$(dirname "$(dirname "$BIN")") $STATE_DIR /run/lock
UNIT
cat > "$WORK/update.path" <<UNIT
[Unit]
Description=Watch Nekopass Agent update requests
[Path]
PathExists=$STATE_DIR/update-request.json
Unit=$SERVICE-update.service
[Install]
WantedBy=multi-user.target
UNIT
install -m 644 "$WORK/update.service" "/etc/systemd/system/$SERVICE-update.service"
install -m 644 "$WORK/update.path" "/etc/systemd/system/$SERVICE-update.path"
install -o root -g root -m 700 "$WORK/nekopass-agent-uninstall" "$UNINSTALLER"
cat > "$WORK/uninstall.service" <<UNIT
[Unit]
Description=Uninstall the requested Nekopass Agent instance
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
$UNINSTALL_EXEC
TimeoutStartSec=240
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=tmpfs
BindPaths=-/root/.ssh
UNIT
cat > "$WORK/uninstall.path" <<UNIT
[Unit]
Description=Watch Nekopass Agent uninstall requests
[Path]
PathExists=$STATE_DIR/uninstall-request.json
Unit=$SERVICE-uninstall.service
[Install]
WantedBy=multi-user.target
UNIT
install -o root -g root -m 644 "$WORK/uninstall.service" "$UNINSTALL_UNIT"
install -o root -g root -m 644 "$WORK/uninstall.path" "$UNINSTALL_PATH"
systemctl daemon-reload
systemctl enable --now "$SERVICE-update.path" "$SERVICE-uninstall.path" >/dev/null
if ((!NO_START)); then
 systemctl enable "$SERVICE" >/dev/null
 systemctl restart "$SERVICE"
 sleep 2
 systemctl is-active --quiet "$SERVICE" || die 'Agent failed to start; previous installation will be restored'
fi
if [[ -f "$WORK/nekopassctl" ]]; then
 bash -n "$WORK/nekopassctl"
 install -d -m 755 /usr/local/bin
 install_shared_tool "$WORK/nekopassctl" /usr/local/bin/nekopassctl
 log 'Service menu installed. Run: nekopassctl'
fi
CHANGED=0
log "Installed $VERSION. Configuration: $ENV_FILE"
log "State preserved at $STATE_DIR. Check: journalctl -u $SERVICE -n 50 --no-pager"
if ((NO_START)); then log "Files installed only. Start with: systemctl enable --now $SERVICE";else log 'Service running. Confirm the node is online and synchronized in the panel.';fi
