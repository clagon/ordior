#!/usr/bin/env bash
set -euo pipefail

usage() {
	cat >&2 <<'USAGE'
Usage: run-ordior-verify-outer-isolation.sh \
  --distro-name NAME --agent-user USER --claude-bin ABSOLUTE_PATH \
  --claude-root ABSOLUTE_PATH --node-root ABSOLUTE_PATH \
  --binary ABSOLUTE_PATH --expected-head SHA --expected-sha256 HEX

Human-operated WSL2 integration test. This starts one temporary systemd
service with sudo, runs three model-backed Claude Code cases, logs out, and
removes its temporary HOME/network namespace. It never stops or unregisters WSL.
USAGE
}

fail() { echo "$1" >&2; exit 2; }

declare -A values=()
while (($#)); do
	case "$1" in
		--distro-name|--agent-user|--claude-bin|--claude-root|--node-root|--binary|--expected-head|--expected-sha256)
			(($# >= 2)) || fail "Missing value for $1"
			key=${1#--}
			[[ -z "${values[$key]+x}" ]] || fail "Duplicate option: $1"
			values[$key]=$2
			shift 2
			;;
		-h|--help) usage; exit 0 ;;
		*) fail "Unknown option: $1" ;;
	esac
done

for key in distro-name agent-user claude-bin claude-root node-root binary expected-head expected-sha256; do
	[[ -n "${values[$key]:-}" ]] || fail "Missing --$key"
done
for key in claude-bin claude-root node-root binary; do
	[[ "${values[$key]}" == /* ]] || fail "--$key must be an absolute path"
done
[[ "${values[expected-head]}" =~ ^[0-9a-f]{40}$ ]] || fail '--expected-head must be a full lowercase commit SHA'
[[ "${values[expected-sha256]}" =~ ^[0-9a-f]{64}$ ]] || fail '--expected-sha256 must be a SHA-256 digest'

script_dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
repo_root=$(git -C "$script_dir/../.." rev-parse --show-toplevel)
current_head=$(git -C "$repo_root" rev-parse HEAD)
[[ "$current_head" == "${values[expected-head]}" ]] || fail 'Checkout HEAD does not match --expected-head'
[[ -f "${values[binary]}" && ! -L "${values[binary]}" ]] || fail 'Published binary must be a regular non-symlink file'
[[ "$(stat -c '%a' "${values[binary]}")" == 555 ]] || fail 'Published binary must have mode 0555'
actual_sha256=$(sha256sum "${values[binary]}" | awk '{print $1}')
[[ "$actual_sha256" == "${values[expected-sha256]}" ]] || fail 'Published binary SHA-256 mismatch'
[[ "$(uname -r)" == *microsoft*WSL2* ]] || fail 'This runner is restricted to WSL2'

echo "Confirm the active WSL distribution is '${values[distro-name]}' and is the dedicated verification distribution."
read -r -p 'Type the distribution name to continue: ' confirmation
[[ "$confirmation" == "${values[distro-name]}" ]] || fail 'WSL distribution confirmation did not match'

unit="ordior-issue7-$(cat /proc/sys/kernel/random/uuid | tr '[:upper:]' '[:lower:]')"
supervisor="$script_dir/ordior-verify-supervisor.py"
set +e
sudo systemd-run \
	--system --wait --pty --collect \
	--unit="$unit" \
	--property="RuntimeDirectory=$unit" \
	--property=RuntimeDirectoryMode=0755 \
	--property=RuntimeDirectoryPreserve=no \
	--property=KillMode=control-group \
	--property=RuntimeMaxSec=900 \
	--property=TimeoutStopSec=5 \
	--property=LimitCORE=0 \
	/usr/bin/unshare --mount --propagation private \
	/usr/bin/python3 -u "$supervisor" \
	--unit "$unit" \
	--distro-name "${values[distro-name]}" \
	--agent-user "${values[agent-user]}" \
	--claude-bin "${values[claude-bin]}" \
	--claude-root "${values[claude-root]}" \
	--node-root "${values[node-root]}" \
	--binary "${values[binary]}" \
	--expected-head "${values[expected-head]}" \
	--expected-sha256 "${values[expected-sha256]}"
service_status=$?
set -e

runtime_dir="/run/$unit"
if [[ -e "$runtime_dir" || -L "$runtime_dir" ]]; then
	echo 'Temporary systemd RuntimeDirectory remains after service exit.' >&2
	service_status=1
fi
load_state=$(sudo systemctl show "$unit" --property=LoadState --value 2>/dev/null || true)
active_state=$(sudo systemctl show "$unit" --property=ActiveState --value 2>/dev/null || true)
tasks_current=$(sudo systemctl show "$unit" --property=TasksCurrent --value 2>/dev/null || true)
if [[ "$load_state" != not-found && ( "$load_state" != loaded || "$active_state" != inactive ) ]]; then
	echo 'Temporary systemd unit is not not-found or loaded/inactive.' >&2
	service_status=1
fi
if [[ "$load_state" == loaded && "$tasks_current" != 0 ]]; then
	echo 'Temporary systemd cgroup still has live tasks.' >&2
	service_status=1
fi
if [[ "$service_status" -ne 0 ]]; then
	echo 'Ordior-Verify integration run failed or cleanup was not confirmed.' >&2
	exit "$service_status"
fi
echo 'Ordior-Verify temporary unit and RuntimeDirectory removal confirmed.'
