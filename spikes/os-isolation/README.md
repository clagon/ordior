# OS isolation probe (Issue #7)

This spike checks Linux namespace availability, a minimal bubblewrap filesystem view, process-group cleanup, and a synthetic loopback endpoint. It creates fixtures only below a fresh mode-0700 temporary directory and removes them on exit. It does not inspect host credentials, existing projects, real sockets, LAN/Tailscale hosts, or remote services. No `sudo`, package install, user creation, firewall change, authentication change, or API request is part of the probe.

## Run

Requirements: Bash, Python 3, Git, bubblewrap, and a Linux `/proc`. The probe does not require root. `inspect` reports host capabilities; `all` also creates temporary fixtures and runs the tests.

```sh
./spikes/os-isolation/probe.sh inspect
./spikes/os-isolation/probe.sh all
```

The bubblewrap view binds `/usr`, `/lib`, and `/lib64` read-only, gives the probe separate writable `/work` and `/home/agent` directories, and uses a fresh tmpfs for `/tmp`. It does not bind `/`, the caller's HOME, `/etc`, or an existing project. The work directory contains a synthetic Git repository. The negative file controls use only a fake secret and a non-connectable `.sock` sentinel under the temporary fixture. If creating a Unix socket is permitted, the probe substitutes a closed fake Unix socket.

The process test forks a worker, child, and grandchild. It first SIGKILLs only the worker and checks whether descendants remain, then SIGKILLs only the process group created by that test and waits for its direct child. Cleanup repeats the owned process-group kill on normal exit or interruption. It never signals a PID or group it did not create.

The network test binds an HTTP endpoint to `127.0.0.1` in the probe process, checks a local positive control, then tries the same endpoint from a fresh network namespace. It makes no external connection. If local socket binding or network-namespace creation is denied, it reports that the endpoint isolation check could not run.

## Observed in this run

Both runs used Linux x86_64 under WSL2, kernel `6.18.58.1-microsoft-standard-WSL2`, a non-root user, no effective capabilities, and seccomp filter mode `2`. ARM64 was not available. No dedicated account was created. The harness-restricted invocation had `NoNewPrivs=1`; a separate host-side invocation had `NoNewPrivs=0` and exposed the user's systemd manager. Results below keep those contexts separate.

| Area | Observation |
| --- | --- |
| Namespaces | Unprivileged user namespace probe succeeded. Direct `unshare --net` was denied. Bubblewrap 0.11.2 created the user/PID/mount view in both contexts. Adding a network namespace was denied in the harness-restricted invocation and succeeded in the host-side invocation. |
| Filesystem | In both contexts, read/write in `/work`, dedicated HOME and tmpfs `/tmp`, read-only `/usr/bin/sh`, isolated local Git init/add/commit, and fake outside-path read/write denial succeeded. The host temporary sentinel was hidden. |
| Symlinks and UID | No symlink escape was attempted. A mount boundary must not bind a parent that contains unapproved paths. A dedicated UID by itself would still read files that are world-readable to that UID; it is not a substitute for a restricted mount view. |
| Processes | In both contexts, after only the worker received SIGKILL, its child and grandchild were both still running. SIGKILL to the test's process group stopped both; the direct worker was collected with `wait`, and no descendant remained running or visible as a zombie at the check. A separate SIGTERM to the probe itself exercised Bash cleanup and left no owned process or group. The transient systemd scope test was unavailable in the harness-restricted context; in the host-side invocation, `systemd-run --user --scope` plus a cgroup-wide SIGKILL stopped the worker, child, and grandchild. A process-group test is not proof against a descendant that calls `setsid` or changes groups. |
| cgroups/systemd | cgroup v2 controllers were visible (`cpuset`, `cpu`, `io`, `memory`, `hugetlb`, `pids`, `rdma`), the cgroup root was not writable, and the process was in `/non-systemd`. The user systemd manager was unavailable in the harness-restricted context and available in the host-side invocation. Only a transient scope was used; no persistent cgroup or unit configuration was created. |
| Local network | In the harness-restricted invocation, binding the synthetic Unix socket and creating a TCP socket were denied with `EPERM`, so the endpoint check could not run. In the host-side invocation, the synthetic loopback endpoint positive control passed and a bubblewrap network namespace could not reach it. No external destination was contacted. |
| Tool availability | Bubblewrap 0.11.2, systemd 255, Go 1.26.2, Git 2.54.0, gh 2.104.0, and Claude Code 2.1.330 were available on the host. Codex was found on PATH; its version was not run by this probe to avoid CLI initialization under the caller's HOME. |
| Development operations | Local Git commit worked inside the minimal mount view. Go build, gh remote operations, Codex App Server, Claude Code execution, and authentication were not tested inside it. Host-side version output does not establish that those tools work in the sandbox. |

`probe.sh all` output is the detailed reproduction. File-view controls succeeded in both contexts. Network and systemd controls depend on the harness restrictions: the host-side run verified only synthetic loopback denial and cgroup-wide process stop, not a production network policy or delegated service configuration.

## Conditions for a fuller verification

- **File and build tools:** keep the project/worktree and HOME as separate writable mounts; expose only required executable/runtime directories read-only. Give Go build caches a separate writable directory. Avoid the complete host HOME and parent directories containing other projects. Repeat the fake-secret and outside-write controls, including a symlink inside `/work` that points toward an unmounted fixture.
- **Git/gh and official harnesses:** the isolated local Git test proves only basic local Git. Test `gh --version` and `codex`/`claude --version` with an isolated HOME and no credentials. Then, only after human approval, test authorized login/token handoff and a limited GitHub App token in a dedicated environment. Do not mount the real authentication HOME or backend private keys. Network access must be narrowly mediated for DNS, authentication, tool updates, and GitHub while rejecting private/LAN/Tailscale destinations; a network namespace that drops all packets does not meet that requirement.
- **Process collection:** use a systemd transient scope or delegated cgroup with a dedicated control group and `KillMode=control-group`; confirm the worker, child, and grandchild all leave the group after normal exit, SIGTERM, SIGKILL, and leader failure. Include a `setsid` descendant. Do not use broad `pkill` or PID scans as a cleanup mechanism.
- **Network endpoint:** the host-side run verified host-to-endpoint success and sandbox-to-host-loopback denial. Still verify a separately allowed test route if the selected design uses a proxy. Do not probe real LAN, Tailscale, Docker, or management endpoints.
- **Host requirements:** validating a dedicated Linux user, delegated systemd/cgroup control, or a network policy requires a suitable isolated Linux/ARM64 machine and human-administered setup. This run did not use `sudo`, install packages, create accounts, alter firewall policy, or change authentication. If those are needed, agree on a disposable test host and have its administrator apply the minimum setup before rerunning the probe.

## Limits

This is a diagnostic spike, not a production sandbox or a reusable sandbox manager. It does not verify malicious code, mount/symlink race resistance, executable allowlisting, authenticated API behavior, Internet allowlisting, resource limits, a dedicated-user boundary, production systemd delegation, or ARM64 behavior. A passing local file test does not demonstrate that the real Codex/Claude/GitHub workflow is operable under the same mount and network policy.
