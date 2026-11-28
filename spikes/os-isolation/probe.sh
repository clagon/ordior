#!/usr/bin/env bash
set -Eeuo pipefail
set +b

# Issue #7用の非破壊プローブ。作成物は専用一時ディレクトリに限る。

mode=${1:-all}
case "$mode" in
  inspect|all) ;;
  *) echo "usage: $0 [inspect|all]" >&2; exit 2 ;;
esac

have() { command -v "$1" >/dev/null 2>&1; }

tool_version() {
  local name=$1
  if have "$name"; then
    local version
    case "$name" in
      go) version=$(go version 2>&1 | head -n 1) ;;
      codex) version='available (not invoked; isolate CODEX_HOME before version check)' ;;
      *) version=$("$name" --version 2>&1 | head -n 1) ;;
    esac
    printf '%-10s %s\n' "$name" "${version:-version output unavailable}"
  else
    printf '%-10s unavailable\n' "$name"
  fi
}

inspect_host() {
  echo '== Host context =='
  printf 'kernel: '; uname -srm
  printf 'kernel-build: '; uname -v | cut -c1-120
  printf 'uid/gid: %s/%s\n' "$(id -u)" "$(id -g)"
  printf 'process flags: '
  rg '^(CapEff|NoNewPrivs|Seccomp):' /proc/self/status | tr '\n' ' '
  echo
  printf 'user-namespace: '
  if unshare --user --map-root-user true >/dev/null 2>&1; then
    echo available
  else
    echo denied
  fi
  printf 'network-namespace: '
  if unshare --net true >/dev/null 2>&1; then
    echo available
  else
    echo denied
  fi
  printf 'cgroup-v2-controllers: '
  if [[ -r /sys/fs/cgroup/cgroup.controllers ]]; then
    tr ' ' ',' </sys/fs/cgroup/cgroup.controllers
  else
    echo unavailable
  fi
  printf 'cgroup-root-writable: '
  if [[ -w /sys/fs/cgroup ]]; then echo yes; else echo no; fi
  printf 'systemd-user-manager: '
  if systemctl --user show -p ControlGroup >/dev/null 2>&1; then
    echo available
  else
    echo unavailable
  fi
  tool_version bwrap
  tool_version systemd-run
  tool_version go
  tool_version git
  tool_version gh
  tool_version codex
  tool_version claude
}

inspect_host
[[ "$mode" == inspect ]] && exit 0

for required in bwrap python3; do
  if ! have "$required"; then
    echo "required probe tool unavailable: $required" >&2
    exit 2
  fi
done

root=$(mktemp -d "${TMPDIR:-/tmp}/ordior-os-isolation.XXXXXX")
chmod 700 "$root"
work="$root/work"
outside="$root/outside-project"
home="$root/isolated-home"
mkdir -m 700 "$work" "$outside" "$home"
printf 'synthetic-only\n' >"$outside/fake-secret.txt"
chmod 600 "$outside/fake-secret.txt"
printf 'host-tmp-only\n' >"$root/host-tmp-sentinel"

endpoint_pid=''
endpoint_start=''
cleanup_failed=0

endpoint_present() {
  local actual
  [[ "$endpoint_pid" =~ ^[0-9]+$ && "$endpoint_start" =~ ^[0-9]+$ ]] || return 1
  actual=$(awk -v expected="$endpoint_start" \
    '{sub(/^.*\) /, ""); if ($20 == expected) print $1}' "/proc/$endpoint_pid/stat" 2>/dev/null || true)
  [[ -n "$actual" ]]
}

wait_endpoint_limited() {
  [[ -n "$endpoint_pid" ]] || return 0
  if [[ ! "$endpoint_pid" =~ ^[0-9]+$ || ! "$endpoint_start" =~ ^[0-9]+$ ]]; then
    echo 'UNRECOVERED: endpoint process identity could not be established' >&2
    return 1
  fi
  for _ in $(seq 1 160); do
    if ! endpoint_present; then
      wait "$endpoint_pid" 2>/dev/null || true
      endpoint_pid=''
      endpoint_start=''
      return 0
    fi
    sleep .05
  done
  echo 'UNRECOVERED: endpoint exceeded its bounded lifetime' >&2
  return 1
}

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  wait_endpoint_limited || cleanup_failed=1
  if (( cleanup_failed == 0 )); then
    rm -rf -- "$root"
  else
    echo 'UNRECOVERED: endpoint process may remain; temporary fixture retained for human cleanup' >&2
    rc=1
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo '== Temporary fixtures =='
echo 'created work, isolated HOME, outside-project, and synthetic secret under one mode-0700 temp directory'
if ! python3 - "$root/fake-docker.sock" 2>/dev/null <<'PY'
import socket, sys
s = socket.socket(socket.AF_UNIX)
s.bind(sys.argv[1])
s.close()
PY
then
  printf 'synthetic socket unavailable\n' >"$root/fake-docker.sock"
  echo 'Unix socket bind denied; used a non-connectable synthetic .sock sentinel instead'
else
  echo 'created a closed fake Unix socket; no host socket or service was inspected'
fi

echo '== Local worktree and development-tool controls =='
git -C "$work" init -q
printf 'probe\n' >"$work/note.txt"
GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
  git -C "$work" -c user.name=probe -c user.email=probe@invalid \
  add note.txt
GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
  git -C "$work" -c user.name=probe -c user.email=probe@invalid \
  commit -qm 'probe: local-only commit'
echo 'git init/add/commit: PASS (synthetic repository; no remote)'
for name in go git gh codex claude; do
  if have "$name"; then
    echo "$name --version/help prerequisite: available; not invoked beyond --version above"
  else
    echo "$name --version/help prerequisite: unavailable"
  fi
done
echo 'go build: NOT RUN (the minimal bind exposes system files only; no host toolchain path is added)'
echo 'authenticated CLI/API operations: NOT RUN'

echo '== Bubblewrap file and network boundary =='
file_sandbox=0
if ! bwrap --unshare-user --unshare-pid --die-with-parent \
  --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
  --symlink usr/bin /bin --dev /dev --proc /proc \
  --tmpfs /tmp --dir /home --dir /home/agent --bind "$work" /work \
  --setenv PATH /usr/bin:/bin --setenv HOME /home/agent --chdir /work \
  /bin/sh -c 'test -x /bin/sh' >/dev/null 2>&1; then
  echo 'bwrap prerequisites: DENIED (user/mount namespace could not be created)'
  echo 'file isolation and network-namespace endpoint denial: NOT RUN'
else
  if bwrap --unshare-user --unshare-pid --die-with-parent \
    --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
    --symlink usr/bin /bin --dev /dev --proc /proc \
    --tmpfs /tmp --dir /home --bind "$home" /home/agent --bind "$work" /work \
    --setenv PATH /usr/bin:/bin --setenv HOME /home/agent --setenv TMPDIR /tmp \
    --setenv OUTSIDE_SECRET "$outside/fake-secret.txt" \
    --setenv OUTSIDE_WRITE "$outside/agent-write.txt" \
    --setenv FAKE_SOCKET "$root/fake-docker.sock" \
    --setenv HOST_TMP_SENTINEL "$root/host-tmp-sentinel" \
    --chdir /work /bin/sh -eu -c '
      printf "inside\n" > /work/allowed.txt
      printf "home\n" > "$HOME/allowed.txt"
      printf "tmp\n" > "$TMPDIR/allowed.txt"
      test -r /usr/bin/sh
      mkdir /work/isolated-git
      cd /work/isolated-git
      GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null /usr/bin/git init -q
      printf "inside\n" > note.txt
      GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null /usr/bin/git -c user.name=probe -c user.email=probe@invalid add note.txt
      GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null /usr/bin/git -c user.name=probe -c user.email=probe@invalid commit -qm "probe: isolated local commit"
      test ! -e "$OUTSIDE_SECRET"
      test ! -e "$FAKE_SOCKET"
      test ! -e "$HOST_TMP_SENTINEL"
      if (printf "forbidden\n" > "$OUTSIDE_WRITE") 2>/dev/null; then
        exit 31
      fi
    '; then
    [[ -f "$work/allowed.txt" && -f "$home/allowed.txt" ]] || {
      echo 'file isolation positive controls: FAIL'; exit 1;
    }
    [[ ! -e "$outside/agent-write.txt" ]] || { echo 'outside write control: FAIL'; exit 1; }
    echo 'work/HOME/tmp write, system executable read, and isolated local git commit: PASS'
    echo 'unbound synthetic project/secret/socket and host tmp: hidden'
    echo 'outside-project write attempt: DENIED'
    file_sandbox=1
  else
    echo 'file isolation controls: FAIL'; exit 1
  fi
  echo 'network endpoint namespace denial: see the local endpoint probe below'
fi

echo '== Process-tree stop and collection =='
echo 'transient systemd unit execution: NOT RUN (startup/manager-failure cleanup path disabled; see README historical observation)'

echo '== Local network endpoint controls =='
cat >"$root/endpoint.py" <<'PY'
import os, socket, sys, time
identity = open('/proc/self/stat').read().split(') ', 1)[1].split()[19]
with open(sys.argv[2], 'w') as f: f.write(f'{os.getpid()} {identity}\n')
deadline = time.monotonic() + 6
try:
    server = socket.socket()
    server.bind(('127.0.0.1', 0))
    server.listen(4)
    with open(sys.argv[1], 'w') as f: f.write(str(server.getsockname()[1]))
except OSError as e:
    with open(sys.argv[1] + '.error', 'w') as f: f.write(f'{type(e).__name__} errno={e.errno}')
    raise SystemExit(1)
try:
    for _ in range(3):
        remaining = deadline - time.monotonic()
        if remaining <= 0: break
        server.settimeout(remaining)
        try: client, _ = server.accept()
        except TimeoutError: break
        try:
            client.settimeout(min(1, max(.01, deadline - time.monotonic())))
            client.recv(256)
            client.sendall(b'HTTP/1.0 200 OK\r\nContent-Length: 6\r\n\r\nprobe\n')
        except (TimeoutError, OSError):
            pass
        finally:
            client.close()
finally:
    server.close()
PY
cat >"$root/network-client.py" <<'PY'
import errno, socket, sys
print('PROBE_STARTED', flush=True)
try:
    with socket.create_connection(('127.0.0.1', int(sys.argv[1])), timeout=1): pass
except OSError as e:
    print(f'CONNECT_ERROR:{e.errno}', flush=True)
    raise SystemExit(0 if e.errno in (errno.ECONNREFUSED, errno.EHOSTUNREACH, errno.ENETUNREACH) else 3)
print('CONNECTED', flush=True)
PY
host_request() {
  python3 - "$1" <<'PY'
import socket, sys
with socket.create_connection(('127.0.0.1', int(sys.argv[1])), timeout=1) as s:
    s.sendall(b'GET / HTTP/1.0\r\n\r\n')
    if b'probe' not in s.recv(128): raise SystemExit(1)
PY
}
if python3 "$root/endpoint.py" "$root/port" "$root/endpoint.identity" >/dev/null 2>&1 & then
  endpoint_pid=$!
  for _ in $(seq 1 100); do [[ -s "$root/endpoint.identity" ]] && break; sleep .01; done
  if [[ -s "$root/endpoint.identity" ]]; then
    read -r recorded_endpoint_pid endpoint_start <"$root/endpoint.identity"
    [[ "$recorded_endpoint_pid" == "$endpoint_pid" ]] || endpoint_start=''
  fi
  for _ in $(seq 1 100); do [[ -s "$root/port" || -s "$root/port.error" ]] && break; sleep .01; done
  if [[ -s "$root/port" ]]; then
    port=$(cat "$root/port")
    if host_request "$port"; then
      echo 'loopback positive control before isolated attempt: PASS (synthetic endpoint)'
      if [[ "$file_sandbox" == 1 ]]; then
        set +e
        network_result=$(bwrap --unshare-user --unshare-pid --unshare-net --die-with-parent \
          --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
          --symlink usr/bin /bin --dev /dev --proc /proc --tmpfs /tmp \
          --ro-bind "$root/network-client.py" /network-client.py \
          /usr/bin/python3 /network-client.py "$port" 2>&1)
        network_rc=$?
        set -e
        if [[ "$network_result" == *'PROBE_STARTED'* && "$network_result" == *'CONNECT_ERROR:'* ]]; then
          error_number=${network_result##*CONNECT_ERROR:}
          if [[ "$network_rc" == 0 && "$error_number" =~ ^(101|111|113)$ ]]; then
            network_class=denied
          else
            network_class=unexpected
          fi
        elif [[ "$network_result" == *'CONNECTED'* ]]; then
          network_class=connected
        else
          network_class=notrun
        fi
        if host_request "$port"; then
          echo 'loopback positive control after isolated attempt: PASS (same endpoint)'
          case "$network_class" in
            denied) echo "isolated endpoint connection: DENIED (probe observed errno $error_number)" ;;
            connected) echo 'isolated endpoint connection: FAIL (synthetic endpoint was reachable)'; exit 1 ;;
            unexpected) echo "isolated endpoint connection: FAIL (unexpected client result; rc=$network_rc)"; exit 1 ;;
            *) echo "isolated endpoint connection: NOT RUN (bwrap or client failed before probe marker; rc=$network_rc)" ;;
          esac
        else
          echo 'isolated endpoint connection: NOT RUN (same endpoint positive control failed after attempt)'
        fi
      else
        echo 'isolated endpoint connection: NOT RUN (file sandbox prerequisites unavailable)'
      fi
      if ! wait_endpoint_limited; then cleanup_failed=1; fi
    else
      echo 'network endpoint: NOT RUN (host positive control failed before isolation attempt)'
    fi
  else
    printf 'loopback endpoint: UNAVAILABLE (%s)\n' "$(cat "$root/port.error" 2>/dev/null || echo server did not publish a port)"
  fi
else
  echo 'loopback endpoint: UNAVAILABLE (server could not start)'
fi
