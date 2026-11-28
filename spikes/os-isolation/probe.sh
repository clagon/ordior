#!/usr/bin/env bash
set -Eeuo pipefail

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
worker_pid=''
worker_group=''
scope_unit=''
scope_launcher_pid=''

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  if [[ -z "$worker_group" && -s "$root/pids.txt.group" ]]; then
    worker_group=$(cat "$root/pids.txt.group" 2>/dev/null || true)
  fi
  if [[ "$worker_group" =~ ^[0-9]+$ ]]; then
    kill -KILL -- "-$worker_group" 2>/dev/null || true
  fi
  if [[ -n "$worker_group" ]]; then
    [[ -z "$worker_pid" ]] || wait "$worker_pid" 2>/dev/null || true
  fi
  if [[ -n "$scope_unit" ]] && systemctl --user show "$scope_unit" >/dev/null 2>&1; then
    systemctl --user kill --kill-whom=all --signal=SIGKILL "$scope_unit" >/dev/null 2>&1 || true
  fi
  [[ -z "$scope_launcher_pid" ]] || wait "$scope_launcher_pid" 2>/dev/null || true
  [[ -z "$endpoint_pid" ]] || { kill "$endpoint_pid" 2>/dev/null || true; wait "$endpoint_pid" 2>/dev/null || true; }
  rm -rf -- "$root"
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
cat >"$root/tree.py" <<'PY'
import os, signal, subprocess, sys, time
pidfile = sys.argv[1]
if len(sys.argv) > 2 and sys.argv[2] == 'worker':
    def stop_worker(signum, frame):
        if os.getpgrp() == os.getpid():
            try: os.killpg(os.getpgrp(), signal.SIGKILL)
            except ProcessLookupError: pass
        raise SystemExit(128 + signum)
    signal.signal(signal.SIGINT, stop_worker)
    signal.signal(signal.SIGTERM, stop_worker)
    open(pidfile + '.group', 'w').write(str(os.getpgrp()))
    child = os.fork()
    if child == 0:
        grandchild = os.fork()
        if grandchild == 0:
            open(pidfile + '.grandchild', 'w').write(str(os.getpid()))
            while True: time.sleep(10)
        open(pidfile + '.child', 'w').write(str(os.getpid()))
        while True: time.sleep(10)
    open(pidfile, 'w').write(f'{os.getpid()} {child}')
    while True: time.sleep(10)

worker = subprocess.Popen([sys.executable, __file__, pidfile, 'worker'], start_new_session=True)
group = worker.pid
open(pidfile + '.group', 'w').write(str(group))
def stop_controller(signum, frame):
    try: os.killpg(group, signal.SIGKILL)
    except ProcessLookupError: pass
    raise SystemExit(128 + signum)
signal.signal(signal.SIGINT, stop_controller)
signal.signal(signal.SIGTERM, stop_controller)
try:
    deadline = time.monotonic() + 3
    while not os.path.exists(pidfile) and time.monotonic() < deadline: time.sleep(.02)
    if not os.path.exists(pidfile): raise SystemExit('worker did not publish its pid tree')
    deadline = time.monotonic() + 3
    pids = []
    while time.monotonic() < deadline:
        try:
            pids = [int(p) for p in open(pidfile).read().split()]
            pids.append(int(open(pidfile + '.grandchild').read()))
            if len(pids) == 3: break
        except (ValueError, OSError): pids = []
        time.sleep(.02)
    if len(pids) != 3 or pids[0] != worker.pid:
        raise SystemExit(f'invalid worker pid tree: observed {len(pids)} pids')
    os.kill(worker.pid, signal.SIGKILL)
    worker.wait(timeout=3)
    time.sleep(.15)
    alive_after_parent = []
    for pid in pids[1:]:
        try:
            state = open(f'/proc/{pid}/stat').read().split(') ', 1)[1][0]
            if state != 'Z': alive_after_parent.append(pid)
        except FileNotFoundError: pass
    print(f'children still running after parent SIGKILL: {len(alive_after_parent)}')
    try: os.killpg(group, signal.SIGKILL)
    except ProcessLookupError: pass
    deadline = time.monotonic() + 3
    remaining = []
    while time.monotonic() < deadline:
        remaining = []
        for pid in pids[1:]:
            try:
                state = open(f'/proc/{pid}/stat').read().split(') ', 1)[1][0]
                if state != 'Z': remaining.append(pid)
            except FileNotFoundError: pass
        if not remaining: break
        time.sleep(.05)
    zombies = []
    for pid in pids[1:]:
        try:
            state = open(f'/proc/{pid}/stat').read().split(') ', 1)[1][0]
            if state == 'Z': zombies.append(pid)
        except FileNotFoundError: pass
    print(f'child/grandchild non-zombie processes after owned process-group SIGKILL: {len(remaining)}')
    print(f'child/grandchild zombies still visible after stop: {len(zombies)}')
    print('direct worker wait/reap: PASS; grandchildren are not waitable by this controller')
    if remaining: raise SystemExit('owned process group retained running descendants')
finally:
    try: os.killpg(group, signal.SIGKILL)
    except ProcessLookupError: pass
    try: worker.wait(timeout=3)
    except subprocess.TimeoutExpired: worker.kill(); worker.wait()
PY
python3 "$root/tree.py" "$root/pids.txt" &
worker_pid=$!
for _ in $(seq 1 150); do
  if [[ -s "$root/pids.txt.group" ]]; then
    worker_group=$(cat "$root/pids.txt.group")
    break
  fi
  if ! kill -0 "$worker_pid" 2>/dev/null; then break; fi
  sleep .02
done
if [[ ! "$worker_group" =~ ^[0-9]+$ ]]; then
  wait "$worker_pid" || true
  worker_pid=''
  echo 'process-group probe: FAIL (worker group was not published)' >&2
  exit 1
fi
wait "$worker_pid"
worker_pid=''
worker_group=''
rm -f "$root/pids.txt.group"

echo '== systemd transient-scope cleanup =='
if systemctl --user show -p ControlGroup >/dev/null 2>&1; then
  scope_unit="ordior-os-isolation-${BASHPID}-${RANDOM}.scope"
  scope_pids="$root/systemd-pids.txt"
  systemd-run --user --scope --unit "$scope_unit" --quiet \
    python3 "$root/tree.py" "$scope_pids" worker >/dev/null 2>&1 &
  scope_launcher_pid=$!
  for _ in $(seq 1 150); do
    if [[ -s "$scope_pids" && -s "$scope_pids.grandchild" ]]; then break; fi
    if ! kill -0 "$scope_launcher_pid" 2>/dev/null; then break; fi
    sleep .02
  done
  if [[ -s "$scope_pids" && -s "$scope_pids.grandchild" ]]; then
    scope_worker=$(awk '{print $1}' "$scope_pids")
    kill -TERM "$scope_worker"
    sleep .05
    kill -0 "$BASHPID"
    echo 'scoped worker SIGTERM: caller stayed alive'
  fi
  if [[ -s "$scope_pids" && -s "$scope_pids.grandchild" ]] && \
    systemctl --user kill --kill-whom=all --signal=SIGKILL "$scope_unit" >/dev/null 2>&1; then
    wait "$scope_launcher_pid" 2>/dev/null || true
    scope_launcher_pid=''
    deadline=$((SECONDS + 3))
    remaining=1
    while (( SECONDS < deadline )); do
      remaining=0
      for pid in $(cat "$scope_pids" "$scope_pids.grandchild"); do
        state=$(awk '{sub(/^.*\\) /, ""); print substr($0, 1, 1)}' "/proc/$pid/stat" 2>/dev/null || true)
        [[ -z "$state" || "$state" == Z ]] || remaining=$((remaining + 1))
      done
      (( remaining == 0 )) && break
      sleep .05
    done
    if (( remaining == 0 )); then
      echo 'transient scope SIGKILL: PASS (worker, child, and grandchild no longer running)'
    else
      echo "transient scope SIGKILL: FAIL ($remaining descendants still running)"
      exit 1
    fi
  else
    echo 'transient scope test: UNAVAILABLE (scope start or cgroup kill was denied)'
  fi
  if [[ -n "$scope_launcher_pid" ]]; then
    systemctl --user kill --kill-whom=all --signal=SIGKILL "$scope_unit" >/dev/null 2>&1 || true
    wait "$scope_launcher_pid" 2>/dev/null || true
    scope_launcher_pid=''
  fi
  scope_unit=''
else
  echo 'transient scope test: NOT RUN (user systemd manager unavailable)'
fi

echo '== Local network endpoint controls =='
cat >"$root/endpoint.py" <<'PY'
import socket, sys
try: s = socket.socket()
except OSError as e:
    open(sys.argv[1] + '.error', 'w').write(f'{type(e).__name__} errno={e.errno}')
    raise SystemExit(1)
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
try: s.bind(('127.0.0.1', 0))
except OSError as e:
    open(sys.argv[1] + '.error', 'w').write(f'{type(e).__name__} errno={e.errno}')
    raise SystemExit(1)
s.listen(1)
open(sys.argv[1], 'w').write(str(s.getsockname()[1]))
for _ in range(2):
    s.settimeout(2)
    try: c, _ = s.accept()
    except TimeoutError: break
    c.recv(128); c.sendall(b'HTTP/1.0 200 OK\r\nContent-Length: 6\r\n\r\nprobe\n'); c.close()
s.close()
PY
if python3 "$root/endpoint.py" "$root/port" >/dev/null 2>&1 & then
  endpoint_pid=$!
  for _ in $(seq 1 100); do [[ -s "$root/port" ]] && break; sleep .01; done
  if [[ -s "$root/port" ]]; then
    port=$(cat "$root/port")
    endpoint_ready=0
    if python3 - "$port" <<'PY'
import socket, sys
s=socket.create_connection(('127.0.0.1', int(sys.argv[1])), timeout=1)
s.sendall(b'GET / HTTP/1.0\r\n\r\n'); data=s.recv(128); s.close()
raise SystemExit(0 if b'probe' in data else 1)
PY
    then
    endpoint_ready=1
    echo 'loopback positive control: PASS (synthetic endpoint only)'
    else
      echo 'loopback positive control: DENIED by environment'
      kill "$endpoint_pid" 2>/dev/null || true; wait "$endpoint_pid" 2>/dev/null || true; endpoint_pid=''
    fi
    if [[ "$endpoint_ready" == 1 && "$file_sandbox" == 1 ]] && bwrap --unshare-user --unshare-pid --unshare-net --die-with-parent \
      --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
      --symlink usr/bin /bin --dev /dev --proc /proc --tmpfs /tmp \
      /usr/bin/python3 -c 'import socket' >/dev/null 2>&1; then
      if bwrap --unshare-user --unshare-pid --unshare-net --die-with-parent \
        --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
        --symlink usr/bin /bin --dev /dev --proc /proc --tmpfs /tmp \
        /usr/bin/python3 -c 'import socket,sys; s=socket.create_connection(("127.0.0.1", int(sys.argv[1])), .5); s.close()' "$port" \
        >/dev/null 2>&1; then
        echo 'isolated loopback negative control: FAIL (endpoint was reachable)'
        exit 1
      else
        echo 'isolated loopback negative control: DENIED (synthetic endpoint unreachable)'
      fi
    elif [[ "$endpoint_ready" == 1 ]]; then
      echo 'isolated loopback negative control: NOT RUN (sandbox prerequisites unavailable)'
    else
      echo 'isolated loopback negative control: NOT RUN (host positive control failed)'
    fi
    wait "$endpoint_pid" 2>/dev/null || true; endpoint_pid=''
  else
    printf 'loopback endpoint: UNAVAILABLE (%s)\n' "$(cat "$root/port.error" 2>/dev/null || echo server could not start)"
    if [[ "$file_sandbox" == 1 ]]; then
      if bwrap --unshare-user --unshare-net --die-with-parent \
        --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
        --symlink usr/bin /bin --dev /dev --proc /proc --tmpfs /tmp \
        /bin/sh -c 'true' >/dev/null 2>&1; then
        echo 'network namespace creation: PASS (endpoint access still untested)'
      else
        echo 'network namespace creation: DENIED'
      fi
    fi
  fi
else
  echo 'loopback endpoint: UNAVAILABLE (server could not start)'
fi
