# OS isolation probe (Issue #7)

This spike checks Linux namespace availability, a minimal bubblewrap filesystem view, the lifetime and cleanup of a synthetic loopback endpoint, and records an earlier transient-service process observation. The current probe does not start a systemd unit. It creates fixtures only below a fresh mode-0700 temporary directory and removes them on exit if endpoint cleanup succeeds. It does not inspect host credentials, existing projects, real sockets, LAN/Tailscale hosts, or remote services. No `sudo`, package install, user creation, firewall change, authentication change, or API request is part of the probe.

## Run

Requirements: Bash, Python 3, Git, `rg`, bubblewrap, and a Linux `/proc`. The probe does not require root. `inspect` reports host capabilities; `all` also creates temporary fixtures and runs the active checks. The process-tree result is always NOT RUN in the current probe; the previous host-side observation is documented below.

```sh
./spikes/os-isolation/probe.sh inspect
./spikes/os-isolation/probe.sh all
```

The bubblewrap view binds `/usr`, `/lib`, and `/lib64` read-only, gives the probe separate writable `/work` and `/home/agent` directories, and uses a fresh tmpfs for `/tmp`. It does not bind `/`, the caller's HOME, `/etc`, or an existing project. The work directory contains a synthetic Git repository. The negative file controls use only a fake secret and a `.sock` path sentinel under the temporary fixture. If creating a Unix socket is permitted, the probe substitutes a closed fake Unix socket. These controls establish path visibility only; they do not test connection attempts to an active host socket.

An earlier host-side run observed a transient systemd unit stop a worker, child, and grandchild. The current probe deliberately does not start that unit: manager failures during asynchronous startup could leave an execution state it cannot safely prove stopped. Accordingly, `probe.sh all` reports the process-tree run as NOT RUN. The earlier successful observation remains historical evidence, not a repeatable guarantee from the current command.

The network test binds an HTTP endpoint to `127.0.0.1` in the probe process, checks the same endpoint from the host both before and after the isolated attempt, then tries a connection from a fresh network namespace. The endpoint has a six-second total lifetime; accepted sockets have finite receive/send timeouts. Cleanup records its PID/start-time, never signals the numeric PID, and waits for that exact identity for at most eight seconds. If identity or exit cannot be confirmed, it reports `UNRECOVERED` and retains the fixture. The probe counts only a Python connection attempt that reports one of the expected Linux unreachable/refused errors as DENIED. Bubblewrap startup failure or a client failure before its marker is NOT RUN; unexpected socket errors are FAIL. It makes no external connection.

Bubblewrap inherits the caller's environment unless explicitly configured otherwise. The current probe sets a small environment for its file tests, but does not establish a secret-isolation boundary for arbitrary variables inherited by other commands. A future verification should use `clearenv`/an explicit allowlist, a dedicated HOME, and synthetic environment-variable sentinels.

## Observed in this run

Both runs used Linux x86_64 under WSL2, kernel `6.18.58.1-microsoft-standard-WSL2`, a non-root user, no effective capabilities, and seccomp filter mode `2`. ARM64 was not available. No dedicated account was created. The harness-restricted invocation had `NoNewPrivs=1`; a separate host-side invocation had `NoNewPrivs=0` and exposed the user's systemd manager. Results below keep those contexts separate.

| Area | Observation |
| --- | --- |
| Namespaces | Unprivileged user namespace probe succeeded. Direct `unshare --net` was denied. Bubblewrap 0.11.2 created the user/PID/mount view in both contexts. Adding a network namespace was denied in the harness-restricted invocation and succeeded in the host-side invocation. |
| Filesystem | In both contexts, read/write in `/work`, dedicated HOME and tmpfs `/tmp`, read-only `/usr/bin/sh`, isolated local Git init/add/commit, and fake outside-path read/write denial succeeded. The host temporary sentinel was hidden. |
| Symlinks and UID | No symlink escape was attempted. A mount boundary must not bind a parent that contains unapproved paths. A dedicated UID by itself would still read files that are world-readable to that UID; it is not a substitute for a restricted mount view. |
| Processes | Earlier exploratory runs observed that killing only a worker left child and grandchild running, and that a transient scope-wide stop removed all three. A later run confirmed transient-service stop and disappearance of all recorded PID/start-time identities. The earlier process-group cleanup path and current automatic unit-start path are disabled. The current probe reports this process-tree check as NOT RUN. |
| cgroups/systemd | cgroup v2 controllers were visible (`cpuset`, `cpu`, `io`, `memory`, `hugetlb`, `pids`, `rdma`), the cgroup root was not writable, and the restricted process was in `/non-systemd`. The user systemd manager was unavailable in the harness-restricted context and available in the host-side invocation. Earlier probes used transient scopes/services; the current probe creates no systemd unit. |
| Local network | In the harness-restricted invocation, binding the synthetic Unix socket and creating a TCP socket were denied with `EPERM`, so the endpoint check could not run. In the host-side rerun, the same synthetic endpoint accepted host connections before and after the isolated attempt; the isolated Python client reported `ECONNREFUSED` (errno 111). The probe classifies only that explicit connection result as DENIED; this is evidence for this WSL2 network namespace run, not a general network policy. No external destination was contacted. |
| Tool availability | Bubblewrap 0.11.2, systemd 255, Go 1.26.2, Git 2.54.0, gh 2.104.0, and Claude Code 2.1.330 were available on the host. Codex was found on PATH; its version was not run by this probe to avoid CLI initialization under the caller's HOME. |
| Development operations | Local Git commit worked inside the minimal mount view. Go build, gh remote operations, Codex App Server, Claude Code execution, and authentication were not tested inside it. Host-side version output does not establish that those tools work in the sandbox. |

`probe.sh all` output is the detailed reproduction. File-view controls succeeded in both contexts. Network controls depend on the harness restrictions: the host-side rerun verified a synthetic loopback connection failure with both positive controls, not a production network policy. The transient systemd process-stop result above came from an earlier run; the current command does not repeat it.

## Conditions for a fuller verification

The candidate composition, preparation gates, and human-run procedure are in
[COMPOSITION.md](COMPOSITION.md). No host setup or authentication change is
performed by this probe.

- **File and build tools:** keep the project/worktree and HOME as separate writable mounts; expose only required executable/runtime directories read-only. Give Go build caches a separate writable directory. Avoid the complete host HOME and parent directories containing other projects. Repeat the fake-secret and outside-write controls, including a symlink inside `/work` that points toward an unmounted fixture.
- **Git/gh and official harnesses:** the isolated local Git test proves only basic local Git. Test `gh --version` and `codex`/`claude --version` with an isolated HOME and no credentials. Then, only after human approval, test authorized login/token handoff and a limited GitHub App token in a dedicated environment. Do not mount the real authentication HOME or backend private keys. Network access must be narrowly mediated for DNS, authentication, tool updates, and GitHub while rejecting private/LAN/Tailscale destinations; a network namespace that drops all packets does not meet that requirement.
- **Process collection:** confirm the transient-service control can stop the worker, child, and grandchild after normal exit, SIGTERM, SIGKILL, and leader failure. Include a descendant that attempts to move cgroups. Do not use broad `pkill` or PID scans as a cleanup mechanism.
- **Network endpoint:** the host-side rerun verified host-to-endpoint success before and after an isolated `ECONNREFUSED` result. Still verify a separately allowed test route if the selected design uses a proxy. Do not probe real LAN, Tailscale, Docker, or management endpoints.
- **Host requirements:** validating a dedicated Linux user, delegated systemd/cgroup control, or a network policy requires a suitable isolated Linux/ARM64 machine and human-administered setup. This run did not use `sudo`, install packages, create accounts, alter firewall policy, or change authentication. If those are needed, agree on a disposable test host and have its administrator apply the minimum setup before rerunning the probe.

## Limits

This is a diagnostic spike, not a production sandbox or a reusable sandbox manager. It does not verify malicious code, mount/symlink race resistance, executable allowlisting, authenticated API behavior, Internet allowlisting, resource limits, a dedicated-user boundary, production systemd delegation, or ARM64 behavior. A passing local file test does not demonstrate that the real Codex/Claude/GitHub workflow is operable under the same mount and network policy.
