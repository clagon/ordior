#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 || "$1" != /* ]]; then
	cat >&2 <<'USAGE'
Usage: prepare-ordior-verify-binary.sh /absolute/path/to/publish-directory

Builds this checkout's claude-code helper without privilege and publishes one
read-only binary for a separately configured Ordior-Verify isolation runner.
It does not configure WSL, systemd, networking, firewall rules, or credentials.
USAGE
	exit 2
fi

if [[ "$(id -u)" -eq 0 ]]; then
	echo 'Refusing to build or publish as root.' >&2
	exit 1
fi
go_version=$(go version)
if [[ ! "$go_version" =~ ^go\ version\ go1\.22\.2([[:space:]]|$) ]]; then
	echo 'This verified preparation path requires Go 1.22.2.' >&2
	exit 1
fi

repo_root=$(git -C "$(dirname "$0")/../.." rev-parse --show-toplevel)
spike_dir="$repo_root/spikes/claude-code"
publish_dir=$1
if [[ -n "$(git -C "$repo_root" status --porcelain)" ]]; then
	echo 'Build requires a clean checkout so the binary matches its reported HEAD.' >&2
	exit 1
fi
if [[ ! -d "$publish_dir" || ! -w "$publish_dir" ]]; then
	echo 'Publish directory must already exist and be writable by this user.' >&2
	exit 1
fi

binary="$publish_dir/claude-code-issue7"
if [[ -e "$binary" ]]; then
	echo 'Refusing to overwrite an existing published binary.' >&2
	exit 1
fi

build_dir=$(mktemp -d)
trap 'rm -rf -- "$build_dir"' EXIT
(cd "$spike_dir" && GO111MODULE=off go build -trimpath -o "$build_dir/claude-code-issue7" .)
install -m 0555 "$build_dir/claude-code-issue7" "$binary"

head=$(git -C "$repo_root" rev-parse HEAD)
digest=$(sha256sum "$binary" | awk '{print $1}')
printf 'binary=%s\nmode=%s\nhead=%s\nsha256=%s\n' \
	"$binary" "$(stat -c '%a' "$binary")" "$head" "$digest"
