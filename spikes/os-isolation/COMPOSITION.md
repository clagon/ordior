# Candidate execution environment (Issue #7)

This is a preparation and field-verification plan, not an approved host
configuration. It combines the useful controls from PR #17 without restoring
the probe's removed process-stop paths. Run privileged steps only on a
disposable Linux VM or device explicitly prepared by its administrator. Do not
apply them to an existing Ordior host or a machine carrying services, secrets,
LAN, or Tailscale access.

## Current evidence and gaps

PR #17 is merged at `62ce32a7c1a166c23eefb00442a4f88609402bae`. Its final probe
checks a restricted bubblewrap mount view, isolated local Git, and a synthetic
loopback connection attempt. It does not start a systemd unit. The earlier
successful transient-unit stop is historical evidence only; the final probe
reports process collection as NOT RUN. Its fake socket checks path visibility,
not connection to a live socket. It does not clear the environment inherited
by arbitrary commands.

The current, read-only `probe.sh inspect` was run in Codex's restricted WSL2
Linux x86_64 context: kernel `6.18.58.1-microsoft-standard-WSL2`, uid/gid
1000/1000, no effective capabilities, `NoNewPrivs=1`, seccomp filter mode 2.
Unprivileged user namespaces were available; network namespace creation was
denied. cgroup v2 controllers were visible, the cgroup root was not writable,
and the user systemd manager was unavailable. Available versions were
bubblewrap 0.11.2, systemd 255, Go 1.26.2, Git 2.54.0, gh 2.104.0, and Claude
Code 2.1.330. Codex was present but not invoked. This context cannot establish
dedicated-user, system-unit, firewall, ARM64, or authenticated workflow
behavior. No host configuration was changed.

## Candidate composition

| Boundary | Candidate | Reason and open check |
| --- | --- | --- |
| Account | A static, non-login `ordior-verify` system user, distinct from the backend and human accounts | Gives host firewall rules a stable UID. Verify UID mapping when bubblewrap creates a user namespace. A UID alone does not hide world-readable files. |
| Files | systemd `ProtectSystem=strict` plus bubblewrap read-only runtime mounts and explicit writable worktree, HOME, Go cache, and tmpfs `/tmp` | Reuses the tested mount-view shape. Keep parent directories that contain other projects and the real credential HOME unmounted. Test symlinks and synthetic environment sentinels. |
| Process lifetime | A transient **system** service owned by systemd, `KillMode=control-group`, finite runtime and stop timeout | Uses cgroup membership instead of signaling numeric PIDs or process groups. Repeat worker/child/grandchild cases and verify only the test unit is stopped. Do not enable a permanent unit for this spike. |
| Network | Host network namespace with a dedicated-UID nftables egress deny policy, or a separately reviewed egress proxy | A network namespace alone drops or disconnects useful egress unless a routed veth/proxy is configured. Verify that UID matching still identifies the process through the selected user-namespace mapping. |
| Credentials | `env -i` with a short explicit environment allowlist and a fresh HOME | Avoids inheriting backend or human credentials. Real login, token handoff, and API use remain a separate human-approved phase. |

The first candidate to test is one dedicated UID, one systemd transient service,
and one bubblewrap process tree. Keep the process in the host network namespace
so an administrator-owned UID policy can see its egress. Add no cgroup
delegation unless the runner proves it needs nested cgroup control. Do not pass
backend keys, mount the real Codex/Claude credential directories, or disable an
inner harness sandbox to make a command pass.

For network policy, start with denying the dedicated UID access to loopback,
host interface addresses, private and link-local IPv4/IPv6 ranges, multicast,
and the Tailscale interface/ranges. Add only a specifically selected DNS
resolver exception if that resolver is required. General public Internet
egress is not a domain allowlist and does not prevent data exfiltration. A
proxy-only design may be preferable, but its allow rules and proxy trust boundary
need their own human decision.

## Human preparation and approval gates

These are steps for an administrator on a disposable Linux test machine. They
are not commands to run on the current workstation. Record the OS, architecture,
kernel, systemd/cgroup mode, bubblewrap version, and whether the target is ARM64.

1. **Choose and isolate the host.** Use a disposable VM/device with a snapshot,
   no production data, no backend credentials, and no routes to management
   networks. Confirm its administrator has console access and can restore the
   snapshot. ARM64 must be a real ARM64 machine or VM; an x86_64 result does not
   cover it.
2. **Check prerequisites without changing them.** Check for systemd system
   manager, cgroup v2, bubblewrap, nftables, Git, Go, gh, and the official
   harness CLIs to be evaluated. If a required package is absent, the reason
   for installing it is to execute this candidate on the target OS. The
   administrator should install only the named distribution packages on the
   disposable image (bubblewrap, nftables, Go/Git, and selected CLIs), record
   versions, and discard the image afterward. Do not add a repository or
   upgrade packages on a shared machine.
3. **Create the test identity and fixtures.** First check that the account name
   and UID are unused. The administrator creates a non-login system user with
   a dedicated home, then creates separate `work`, `cache`, and fixture
   directories owned by that user with no shared group access. Use only a
   synthetic secret file, an unbound fake socket path, and a local synthetic
   Git repository. No real secrets or service sockets belong in these paths.
4. **Run one bounded system service.** The administrator starts a transient
   system service for the dedicated user with `KillMode=control-group`,
   `RuntimeMaxSec=60`, `TimeoutStopSec=5`, `NoNewPrivileges=yes`,
   `ProtectSystem=strict`, and `ProtectHome=yes`. Permit writes only to the
   fixture worktree, HOME, and cache paths. Its command should use
   `env -i` and bubblewrap with read-only runtime/tool mounts, separate writable
   `/work`, `/home/agent`, and Go cache mounts, tmpfs `/tmp`, and no bind of the
   host root or human credential directories. Mount only tool paths that exist
   on that image. Confirm local `git init/add/commit`, a Go build using the
   prepared module cache, and CLI `--version`/`--help` all run without login or
   API calls. A build blocked by missing modules is NOT RUN until an
   administrator prepares the cache; do not add network access to the build
   merely to make it pass.
5. **Check file denials.** Inside the same view, verify work/HOME/cache writes,
   runtime reads, fake-secret and fake-socket invisibility, and denied writes
   outside the mounted paths. Include a symlink in `/work` to a synthetic
   unmounted fixture and confirm it stays inaccessible. Check a synthetic
   environment-variable sentinel is absent after `env -i`. Do not search the
   host for real secrets, projects, sockets, or devices.
6. **Test UID firewall matching only on the disposable host.** First verify
   the dedicated user's numeric UID and that the proposed table name is unused.
   The administrator may add a separately named nftables table and output base
   chain containing rules scoped to `meta skuid <test-uid>`. Drop loopback,
   the test host's own addresses, private/link-local/multicast ranges, and the
   Tailscale interface/ranges for both IP families. Put a narrow DNS exception
   for the selected resolver before private-address denies, if needed. Never
   run `nft flush ruleset`, replace a shared table, or edit the machine's
   existing firewall configuration. Keep the ruleset in one file so the
   administrator can review it before a single `nft -f` apply. Exact addresses,
   interface names, resolver, priority, and existing base-chain interactions
   are host-specific and must be filled in by that administrator; this runbook
   does not claim a universal paste-ready ruleset.
7. **Collect synthetic network controls.** Use only a local synthetic endpoint
   and a controlled test route chosen by the administrator. Confirm the
   dedicated UID cannot reach loopback/private/Tailscale controls and that the
   intended DNS and approved egress route work. Do not attempt real LAN,
   Tailscale, Docker, host-management, or service destinations. If a public
   endpoint or any real egress is required, stop for human approval of the
   destination, data, and time window. No authenticated GitHub/Codex/Claude
   request is part of this phase.
8. **Check process collection.** Start a harmless worker with child and
   grandchild inside the transient unit. Exercise normal completion, bounded
   stop, and a leader that exits unexpectedly. Stop or kill only the named
   transient unit through systemd, then verify its recorded cgroup is empty.
   Do not signal a PID/PGID, use `pkill`, or scan and kill processes. Repeat a
   SIGKILL case only if the administrator can target the unit's cgroup and
   confirm cleanup without affecting other processes.

### Administrator command examples

The following are examples for a disposable Debian/Ubuntu image only. They
require an administrator and are proposals for the human-run phase, not actions
performed for this PR. Check the OS-specific `nologin` path and unused account
name/UID first.

```sh
# Optional prerequisite install on the disposable image only.
sudo apt-get install --no-install-recommends bubblewrap nftables git golang-go

# Create a private test account and separate writable fixtures.
getent passwd ordior-verify  # must return no entry
sudo install -d -m 0755 /var/lib/ordior-verify
sudo useradd --system --user-group --create-home \
  --home-dir /var/lib/ordior-verify/home \
  --shell /usr/sbin/nologin ordior-verify
sudo install -d -o ordior-verify -g ordior-verify -m 0700 \
  /var/lib/ordior-verify/work /var/lib/ordior-verify/cache
```

For gh/Codex/Claude, use their approved distribution-specific installation
instructions only if those CLIs are part of the selected test. Installation may
add vendor repositories or change package state, so prefer discarding the VM
over trying to remove dependencies from a shared system. Do not log in during
this phase.

After replacing `<test-uid>`, interface names, resolver, and host addresses with
values selected for the disposable machine, the reviewed nftables file should
create only a fresh `inet ordior_issue7` table with an `output` base chain
(`type filter hook output priority 0; policy accept`). Scope each deny rule to
`meta skuid <test-uid>` and include IPv4 and IPv6 loopback, private, link-local,
multicast, host-address, and Tailscale destinations. Add resolver-specific UDP
and TCP port 53 exceptions before the private-address denies only when needed.
Then validate and apply that one file:

```sh
sudo nft -c -f /tmp/ordior-issue7.nft  # parse/check only
sudo nft -f /tmp/ordior-issue7.nft    # apply reviewed test table
sudo nft list table inet ordior_issue7
```

Do not create the file by copying the placeholders literally. Review the
expanded rules and host firewall chain ordering first. Stop the test service
before removing the table. The narrow rollback is:

```sh
sudo nft delete table inet ordior_issue7
sudo userdel ordior-verify
sudo rm -rf -- /var/lib/ordior-verify
```

Run rollback only after confirming the named service is stopped and its cgroup
empty, and verify the test table is absent. These commands remove only the
dedicated test table, account, and fixture directory. The disposable VM
snapshot remains the preferred way to restore package and host state.

### Effects and removal

- **Privilege and account:** creating a system user and its directories requires
  administrator privilege and adds an account/UID on that test host. After all
  test units stop, remove only the test user's fixture directories and account.
  Discarding the VM is the preferred rollback. Do not reuse a UID while a test
  process or file owned by it remains.
- **Packages:** installation changes the test image's package state. Do not
  remove shared libraries or tools from a shared host to roll back; discard the
  disposable image instead.
- **systemd:** a transient unit temporarily adds one runtime unit/cgroup. It is
  not enabled at boot. Stop that exact unit, confirm its cgroup is empty, and
  let `--collect`/systemd remove it. Do not stop any pre-existing service.
- **Firewall:** a new dedicated table affects packets for the selected UID
  while it exists. It may break that user's egress, including DNS. Apply only
  on the disposable test host after reviewing the expanded addresses and
  chain ordering. Roll back by deleting only the named test table, then verify
  that table is absent and the pre-test ruleset is otherwise unchanged. Never
  flush the full ruleset. Snapshot restoration is the fallback.
- **Authentication/API:** this plan makes no credential, login, token, or API
  change. Testing real auth or an external API requires a separately approved
  disposable environment, exact account/token scope, destination, and cleanup
  plan. Do not mount a backend private key into the test service.

## Result record and adoption decision

For each test, record the host class/architecture, kernel and tool versions,
exact transient unit properties, mount list, UID mapping, nftables test table
and rollback result, command, expected/observed output, and whether it was
PASS, DENIED, FAIL, or NOT RUN. Exclude environment identifiers, addresses,
credentials, and unrelated host logs from public artifacts. A denied startup is
not evidence that a boundary worked; mark dependent controls NOT RUN.

Do not call the candidate adopted until the owner reviews the evidence,
remaining risks, egress policy, and ARM64 result. Dedicated-user isolation,
systemd child collection, UID firewall matching through bubblewrap, useful
developer operations in the combined view, external DNS/egress, harness
coexistence, authenticated operations, and ARM64 remain unverified here.
