#!/usr/bin/env bash
set -euo pipefail

usage() {
	cat >&2 <<'USAGE'
Usage: run-ordior-verify-outer-isolation.sh \
  --distro-name NAME --agent-user USER --claude-bin ABSOLUTE_PATH \
  --claude-root ABSOLUTE_PATH --node-root ABSOLUTE_PATH \
  --binary ABSOLUTE_PATH --expected-head SHA --expected-sha256 HEX \
  [--mode integration|cli-startup-only]

Human-operated WSL2 verification. The default integration mode runs three
model-backed Claude Code cases. cli-startup-only blocks all network traffic and
checks only bubblewrap, Claude Code, and Node.js startup. Both modes use one
temporary systemd service and remove their temporary HOME/network namespace.
Neither mode stops or unregisters WSL.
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
		--mode)
			(($# >= 2)) || fail "Missing value for $1"
			[[ -z "${values[mode]+x}" ]] || fail 'Duplicate option: --mode'
			values[mode]=$2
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
mode=${values[mode]:-integration}
[[ "$mode" == integration || "$mode" == cli-startup-only ]] || fail '--mode must be integration or cli-startup-only'
mode_args=(--mode "$mode")

script_dir=$(cd -- "$(dirname -- "$0")" && pwd -P)
repo_root=$(git -C "$script_dir/../.." rev-parse --show-toplevel)
current_head=$(git -C "$repo_root" rev-parse HEAD)
[[ "$current_head" == "${values[expected-head]}" ]] || fail 'Checkout HEAD does not match --expected-head'
[[ -z "$(git -C "$repo_root" status --porcelain --untracked-files=all)" ]] || fail 'Checkout must be clean before the human-operated run'
[[ -f "${values[binary]}" && ! -L "${values[binary]}" ]] || fail 'Published binary must be a regular non-symlink file'
[[ "$(stat -c '%a' "${values[binary]}")" == 555 ]] || fail 'Published binary must have mode 0555'
actual_sha256=$(sha256sum "${values[binary]}" | awk '{print $1}')
[[ "$actual_sha256" == "${values[expected-sha256]}" ]] || fail 'Published binary SHA-256 mismatch'
[[ "$(uname -r)" == *microsoft*WSL2* ]] || fail 'This runner is restricted to WSL2'
[[ -n "${WSL_DISTRO_NAME:-}" ]] || fail 'WSL_DISTRO_NAME is unavailable; no privileged command was run'
[[ "${WSL_DISTRO_NAME}" == "${values[distro-name]}" ]] || fail 'Requested distribution does not match WSL_DISTRO_NAME; no privileged command was run'

echo "Confirm the active WSL distribution is '${values[distro-name]}' and is the dedicated verification distribution."
read -r -p 'Type the distribution name to continue: ' confirmation
[[ "$confirmation" == "${values[distro-name]}" ]] || fail 'WSL distribution confirmation did not match'

unit="ordior-issue7-$(cat /proc/sys/kernel/random/uuid | tr '[:upper:]' '[:lower:]')"
stage_dir="/run/${unit}-stage"
supervisor="$script_dir/ordior-verify-supervisor.py"
supervisor_sha256=$(sha256sum "$supervisor" | awk '{print $1}')
stage_created=0
cleanup_stage() {
	local status=$?
	local safe_to_remove=1
	set +e
	if ((stage_created)); then
		if [[ "$unit" =~ ^ordior-issue7-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ && "$stage_dir" == "/run/${unit}-stage" ]]; then
			load_state=$(sudo systemctl show "$unit" --property=LoadState --value 2>/dev/null)
			active_state=$(sudo systemctl show "$unit" --property=ActiveState --value 2>/dev/null)
			if [[ "$load_state" == loaded ]]; then
				if [[ "$active_state" != inactive ]]; then
					sudo systemctl stop "$unit" || status=1
				fi
				active_state=$(sudo systemctl show "$unit" --property=ActiveState --value 2>/dev/null)
				tasks_current=$(sudo systemctl show "$unit" --property=TasksCurrent --value 2>/dev/null)
				if [[ ( "$active_state" != inactive && "$active_state" != failed ) || "$tasks_current" != 0 ]]; then
					echo 'Temporary systemd cgroup state is not confirmed inactive during staging cleanup.' >&2
					status=1
					safe_to_remove=0
				fi
			elif [[ "$load_state" != not-found ]]; then
				echo 'Temporary systemd unit state is unknown during staging cleanup.' >&2
				status=1
				safe_to_remove=0
			fi
			if ((safe_to_remove)); then
				sudo rm -f -- "$stage_dir/ordior-verify-supervisor.py" "$stage_dir/permission-probe" || status=1
				sudo rmdir -- "$stage_dir" || status=1
				if [[ -e "$stage_dir" || -L "$stage_dir" ]]; then
					echo 'Root-owned staging directory remains after cleanup.' >&2
					status=1
				fi
			fi
		else
			echo 'Refusing cleanup of an unexpected staging path.' >&2
			status=1
		fi
	fi
	exit "$status"
}
trap cleanup_stage EXIT
[[ ! -e "$stage_dir" && ! -L "$stage_dir" ]] || fail 'Temporary staging path already exists'
sudo mkdir -m 0700 -- "$stage_dir"
stage_created=1
sudo install -o root -g root -m 0555 -- "$supervisor" "$stage_dir/ordior-verify-supervisor.py"
sudo install -o root -g root -m 0555 -- "${values[binary]}" "$stage_dir/permission-probe"
staged_supervisor_sha256=$(sudo sha256sum "$stage_dir/ordior-verify-supervisor.py" | awk '{print $1}')
[[ "$staged_supervisor_sha256" == "$supervisor_sha256" ]] || fail 'Staged root supervisor content changed'
staged_binary_sha256=$(sudo sha256sum "$stage_dir/permission-probe" | awk '{print $1}')
[[ "$staged_binary_sha256" == "${values[expected-sha256]}" ]] || fail 'Staged verification binary digest mismatch'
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
	/usr/bin/python3 -u "$stage_dir/ordior-verify-supervisor.py" \
	--unit "$unit" \
	--distro-name "${values[distro-name]}" \
	--agent-user "${values[agent-user]}" \
	--claude-bin "${values[claude-bin]}" \
	--claude-root "${values[claude-root]}" \
	--node-root "${values[node-root]}" \
	--binary "$stage_dir/permission-probe" \
	--expected-head "${values[expected-head]}" \
	--expected-sha256 "${values[expected-sha256]}" \
	"${mode_args[@]}"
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
	if [[ "$mode" == cli-startup-only ]]; then
		echo 'Ordior-Verify CLI startup run failed or cleanup was not confirmed.' >&2
	else
		echo 'Ordior-Verify integration run failed or cleanup was not confirmed.' >&2
	fi
	exit "$service_status"
fi
echo 'Ordior-Verify temporary unit and RuntimeDirectory removal confirmed.'
