#!/usr/bin/env python3
"""Build and remove one temporary outer isolation for the Issue 7 human test."""

import argparse
import hashlib
import ipaddress
import json
import os
import pathlib
import platform
import pwd
import re
import shutil
import signal
import stat
import subprocess
import sys
import time


DOMAINS = (
    "api.anthropic.com",
    "claude.ai",
    "claude.com",
    "platform.claude.com",
)
EXPECTED = {
    "bwrap": "0.9.0",
    "nftables": "1.0.9",
    "slirp4netns": "1.2.1",
    "socat": "1.8.0.0",
    "rg": "14.1.0",
    "node": "v24.22.3",
    "claude": "2.1.330",
}

CLI_EXEC_FAILURE_MARKER = "ORDIOR_CLI_EXEC_FAILED"
CLI_EXEC_LAUNCHER = "\n".join(
    (
        "import os, sys",
        "try:",
        "    os.execv(sys.argv[1], sys.argv[1:])",
        "except OSError:",
        f"    sys.stderr.write('{CLI_EXEC_FAILURE_MARKER}\\n')",
        "    sys.exit(125)",
    )
)
TABLE = "ordior_egress"
MODE_INTEGRATION = "integration"
MODE_CLI_STARTUP_ONLY = "cli-startup-only"
PROBE_SANDBOX_PATH = "/opt/ordior-probe/claude-code-issue7"
MOUNTED_PATHS = []
WORK_DEADLINE = None
CLEANUP_MODE = False


class SetupError(RuntimeError):
    """An isolation precondition or cleanup operation failed."""


class DiagnosticFailure(SetupError):
    """A startup diagnostic failure with only a fixed class and optional status."""

    CLASSES = {
        "bubblewrap_start_failure",
        "namespace_mount_permission_failure",
        "cli_exec_failure",
        "nonzero_exit",
        "timeout",
        "version_mismatch",
        "unknown",
    }

    def __init__(self, error_class, exit_code=None):
        self.error_class = error_class if error_class in self.CLASSES else "unknown"
        self.exit_code = exit_code if isinstance(exit_code, int) and 0 <= exit_code <= 255 else None
        super().__init__(self.error_class)


class NetworkNamespaceState:
    """Track only the namespace handle and firewall created by this run."""

    def __init__(self):
        self.handle_created = False
        self.shared_identity = None
        self.identity = None
        self.separated = False
        self.verified = False
        self.firewall_installed = False


def run(command, *, input_text=None, check=True, capture=False, timeout=30, pass_fds=(), kill_process_group=False):
    """Run one fixed argument vector and keep command output out of logs."""
    if WORK_DEADLINE is not None and not CLEANUP_MODE:
        remaining = WORK_DEADLINE - time.monotonic()
        if remaining <= 0:
            raise SetupError("600-second work budget exhausted; cleanup reserve remains")
        timeout = min(timeout, remaining)
    if kill_process_group:
        process = subprocess.Popen(
            command,
            stdin=subprocess.PIPE if input_text is not None else None,
            text=True,
            stdout=subprocess.PIPE if capture else None,
            stderr=subprocess.PIPE if capture else None,
            pass_fds=pass_fds,
            start_new_session=True,
        )
        try:
            stdout, stderr = process.communicate(input=input_text, timeout=timeout)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except OSError:
                process.kill()
                process.wait()
                if process.stdout is not None:
                    process.stdout.close()
                if process.stderr is not None:
                    process.stderr.close()
                raise
            process.communicate()
            raise
        result = subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
    else:
        result = subprocess.run(
            command,
            input=input_text,
            text=True,
            check=False,
            stdout=subprocess.PIPE if capture else None,
            stderr=subprocess.PIPE if capture else None,
            timeout=timeout,
            pass_fds=pass_fds,
        )
    if check and result.returncode != 0:
        raise SetupError(f"command failed: {pathlib.Path(command[0]).name} (status {result.returncode})")
    return result


def version(command, expected):
    """Require a known tool version without printing unrelated command output."""
    result = run(command, capture=True)
    if not version_matches(result.stdout + result.stderr, expected):
        raise SetupError(f"unsupported tool version: {pathlib.Path(command[0]).name}")


def version_matches(output, expected):
    """Match a full version token, except systemd's pinned major version."""
    if expected == "systemd 255":
        return re.search(r"(?<![A-Za-z0-9_])systemd\s+255(?![A-Za-z0-9_])", output) is not None
    versions = re.findall(r"(?<![A-Za-z0-9_.+-])v?\d+(?:\.\d+)+(?![A-Za-z0-9_.+-])", output)
    expected_version = expected.removeprefix("v")
    return any(version.removeprefix("v") == expected_version for version in versions)


def account_preflight(user):
    """Require an unused, non-root dedicated account and all fixed dependencies."""
    entry = pwd.getpwnam(user)
    if entry.pw_uid == 0 or entry.pw_gid == 0:
        raise SetupError("agent account must not be root")
    ps = run(["/usr/bin/ps", "-u", user, "-o", "pid="], check=False, capture=True)
    check_agent_idle_result(ps.returncode, ps.stdout, ps.stderr)
    supervisor = pathlib.Path(__file__).resolve(strict=True)
    for path in (supervisor, *supervisor.parents):
        writable = run(["/usr/sbin/runuser", "-u", user, "--", "/usr/bin/test", "-w", str(path)], check=False)
        if writable.returncode == 0:
            raise SetupError("agent UID can modify the root supervisor path")
        if writable.returncode != 1:
            raise SetupError("could not verify root supervisor path permissions")
    if not pathlib.Path("/dev/net/tun").exists():
        raise SetupError("/dev/net/tun is unavailable")
    for command in (
        "/usr/bin/bwrap", "/usr/sbin/nft", "/usr/bin/nsenter", "/usr/bin/unshare",
        "/usr/bin/slirp4netns", "/usr/bin/socat", "/usr/bin/getent", "/usr/sbin/runuser",
        "/usr/bin/setpriv", "/usr/bin/mount", "/usr/bin/umount", "/usr/bin/mountpoint",
        "/usr/bin/ip", "/usr/bin/readlink", "/usr/bin/sha256sum", "/usr/bin/ps",
        "/usr/bin/systemctl", "/usr/bin/python3",
    ):
        if not pathlib.Path(command).is_file():
            raise SetupError(f"required dependency is missing: {pathlib.Path(command).name}")
    version(["/usr/bin/bwrap", "--version"], EXPECTED["bwrap"])
    version(["/usr/sbin/nft", "--version"], EXPECTED["nftables"])
    version(["/usr/bin/slirp4netns", "--version"], EXPECTED["slirp4netns"])
    version(["/usr/bin/socat", "-V"], EXPECTED["socat"])
    version(["/usr/bin/rg", "--version"], EXPECTED["rg"])
    version(["/usr/bin/systemd-run", "--version"], "systemd 255")
    return entry


def verify_artifact(args):
    """Verify the reviewed source head and non-writable published binary."""
    binary = pathlib.Path(args.binary)
    info = binary.lstat()
    if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o555 or info.st_uid != 0:
        raise SetupError("staged binary must be a root-owned regular 0555 file")
    digest = hashlib.sha256(binary.read_bytes()).hexdigest()
    if digest != args.expected_sha256:
        raise SetupError("published binary SHA-256 mismatch")
    if not re.fullmatch(r"ordior-issue7-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-stage", binary.parent.name):
        raise SetupError("published binary is outside the temporary root-owned staging directory")
    stage_info = binary.parent.stat()
    if stage_info.st_uid != 0 or stat.S_IMODE(stage_info.st_mode) != 0o700:
        raise SetupError("binary staging directory must be root-owned and mode 0700")
    if not re.fullmatch(r"[0-9a-f]{40}", args.expected_head):
        raise SetupError("expected source head is not a full commit SHA")
    if not re.fullmatch(r"[0-9a-f]{64}", args.expected_sha256):
        raise SetupError("expected binary digest is not a SHA-256")
    ensure_agent_cannot_write((binary, binary.parent), args.agent_user)


def check_agent_idle_result(returncode, stdout, stderr):
    """Accept ps's empty-result exit codes and reject ambiguous failures."""
    if returncode not in (0, 1) or stderr.strip():
        raise SetupError("could not verify that the agent UID is unused")
    if stdout.strip():
        raise SetupError("agent UID already has a running process")


def validate_runtime_paths(claude_bin, claude_root, node_root):
    """Resolve CLI and Node independently under their configured read-only roots."""
    cli = pathlib.Path(claude_bin).resolve(strict=True)
    cli_root = pathlib.Path(claude_root).resolve(strict=True)
    node_root = pathlib.Path(node_root).resolve(strict=True)
    node = (node_root / "bin" / "node").resolve(strict=True)
    if not cli.is_file() or cli_root not in cli.parents:
        raise SetupError("Claude CLI must be a file below the supplied CLI root")
    if not node.is_file() or node_root not in node.parents:
        raise SetupError("Node.js must be a file below the supplied Node root")
    if not os.access(cli, os.X_OK) or not os.access(node, os.X_OK):
        raise SetupError("Claude CLI and Node.js must be executable")
    return cli, cli_root, node, node_root


def ensure_agent_cannot_write(paths, agent):
    """Reject a runtime tree when the dedicated UID can replace files or parents."""
    checked = set()
    for candidate in paths:
        for path in (pathlib.Path(candidate), *pathlib.Path(candidate).parents):
            key = str(path)
            if key in checked:
                continue
            checked.add(key)
            result = run(["/usr/sbin/runuser", "-u", agent, "--", "/usr/bin/test", "-w", key], check=False)
            if result.returncode == 0:
                raise SetupError("agent UID can modify a configured runtime path")
            if result.returncode != 1:
                raise SetupError("could not verify configured runtime path permissions")


def ensure_agent_can_read_execute(paths, agent):
    """Require the dedicated UID to traverse parents and read/execute fixed files."""
    checked = set()
    for candidate in paths:
        candidate = pathlib.Path(candidate)
        for path in (candidate, *candidate.parents):
            key = str(path)
            if key in checked:
                continue
            checked.add(key)
            result = run(
                ["/usr/sbin/runuser", "-u", agent, "--", "/usr/bin/test", "-r", key, "-a", "-x", key],
                check=False,
            )
            if result.returncode != 0:
                raise SetupError("agent UID cannot read or execute a configured runtime path")


def run_reported_phase(name, action):
    """Report a fixed phase label and error class without command details."""
    print(f"ordior-verify: phase={name} status=started", flush=True)
    try:
        result = action()
    except Exception as exc:
        details = diagnostic_failure_details(exc)
        print(f"ordior-verify: phase={name} status=failed {details}", file=sys.stderr, flush=True)
        raise
    print(f"ordior-verify: phase={name} status=passed", flush=True)
    return result


def record_failure(errors, phase, error):
    """Record a fixed phase and classification without exposing exception text."""
    details = diagnostic_failure_details(error)
    print(f"ordior-verify: phase={phase} status=failed {details}", file=sys.stderr, flush=True)
    errors.append(error)


def diagnostic_failure_details(error):
    """Return fixed diagnostic fields without including exception messages."""
    if isinstance(error, subprocess.TimeoutExpired):
        return "error_class=timeout"
    if isinstance(error, DiagnosticFailure):
        details = f"error_class={error.error_class}"
        if error.exit_code is not None:
            details += f" exit_code={error.exit_code}"
        return details
    return "error_class=unknown"


def run_with_cleanup(action, cleanup, errors):
    """Accumulate setup failure and always run cleanup before returning."""
    try:
        action()
    except Exception as exc:
        errors.append(exc)
    finally:
        cleanup()


def create_netns_handle(runtime, netns, uid=0, gid=0):
    """Create exactly one empty root-owned namespace mountpoint in RuntimeDirectory."""
    runtime = pathlib.Path(runtime).resolve(strict=True)
    netns = pathlib.Path(netns)
    if netns.name != "netns" or netns.parent.resolve(strict=True) != runtime:
        raise SetupError("network namespace handle is outside the temporary RuntimeDirectory")
    flags = os.O_CREAT | os.O_EXCL | os.O_WRONLY | getattr(os, "O_NOFOLLOW", 0)
    descriptor = os.open(netns, flags, 0o600)
    try:
        os.fchown(descriptor, uid, gid)
        os.fchmod(descriptor, 0o600)
    except Exception:
        os.close(descriptor)
        netns.unlink()
        raise
    os.close(descriptor)
    return netns


def publish_runtime_binary(source, runtime, uid=0, gid=0):
    """Copy the staged probe to a root-owned readable RuntimeDirectory path."""
    runtime = pathlib.Path(runtime)
    if runtime != runtime.resolve(strict=True):
        raise SetupError("RuntimeDirectory path must not contain a symlink")
    runtime_info = runtime.lstat()
    bin_dir = runtime / "bin"
    bin_info = bin_dir.lstat()
    for path, info in ((runtime, runtime_info), (bin_dir, bin_info)):
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != uid or info.st_gid != gid or stat.S_IMODE(info.st_mode) != 0o755:
            raise SetupError("RuntimeDirectory and bin must be fixed-owner 0755 directories")
    destination = bin_dir / "permission-probe"
    flags = os.O_CREAT | os.O_EXCL | os.O_WRONLY | getattr(os, "O_NOFOLLOW", 0)
    descriptor = os.open(destination, flags, 0o500)
    try:
        os.fchown(descriptor, uid, gid)
        with open(source, "rb") as original, os.fdopen(descriptor, "wb") as published:
            shutil.copyfileobj(original, published)
            published.flush()
            os.fchmod(published.fileno(), 0o555)
        validate_runtime_binary(destination, runtime, uid, gid)
        return destination
    except Exception:
        try:
            os.close(descriptor)
        except OSError:
            pass
        destination.unlink()
        raise


def validate_runtime_binary(binary, runtime, uid=0, gid=0):
    """Require the probe and every RuntimeDirectory parent to have fixed safe modes."""
    runtime = pathlib.Path(runtime)
    if runtime != runtime.resolve(strict=True):
        raise SetupError("RuntimeDirectory path must not contain a symlink")
    expected = runtime / "bin" / "permission-probe"
    binary = pathlib.Path(binary)
    if binary != expected:
        raise SetupError("runtime probe path is outside the fixed bin directory")
    for path, mode in ((runtime, 0o755), (runtime / "bin", 0o755)):
        info = path.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != uid or info.st_gid != gid or stat.S_IMODE(info.st_mode) != mode:
            raise SetupError("runtime probe parent is not a fixed-owner searchable directory")
    info = binary.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_uid != uid or info.st_gid != gid or stat.S_IMODE(info.st_mode) != 0o555:
        raise SetupError("runtime probe is not a fixed-owner regular 0555 file")
    return binary


def run_in_netns(netns, command, *, input_text=None, check=True, capture=False, timeout=30, pass_fds=(), kill_process_group=False):
    """Run one fixed command in this temporary network namespace."""
    return run(
        ["/usr/bin/nsenter", f"--net={netns}", "--", *command],
        input_text=input_text,
        check=check,
        capture=capture,
        timeout=timeout,
        pass_fds=pass_fds,
        kill_process_group=kill_process_group,
    )


def read_network_identity(netns):
    """Read only a namespace equality token; callers never log its value."""
    result = run_in_netns(netns, ["/usr/bin/readlink", "/proc/self/ns/net"], capture=True)
    return result.stdout.strip()


def require_verified_netns(state, netns, *, require_verified=True):
    """Require the exact distinct namespace identity recorded by this run."""
    if not state.separated or state.identity is None or state.identity == state.shared_identity:
        raise SetupError("network namespace isolation has not been verified")
    if require_verified and not state.verified:
        raise SetupError("network namespace guard has not completed")
    if read_network_identity(netns) != state.identity:
        raise SetupError("network namespace identity changed during verification")


def run_nft(state, netns, command, *, require_verified=True, **kwargs):
    """Run nft only after confirming this run's recorded isolated namespace."""
    if not command or command[0] != "/usr/sbin/nft":
        raise SetupError("only fixed nftables commands may use the namespace guard")
    require_verified_netns(state, netns, require_verified=require_verified)
    return run_in_netns(netns, command, **kwargs)


def create_netns(runtime, netns, state):
    """Create a root-owned persistent namespace after checking shared isolation."""
    state.shared_identity = os.readlink("/proc/self/ns/net")
    create_netns_handle(runtime, netns)
    state.handle_created = True
    run(["/usr/bin/unshare", f"--net={netns}", "/usr/bin/true"])
    if netns.stat().st_uid != 0:
        raise SetupError("network namespace handle is not root-owned")
    isolated = read_network_identity(netns)
    if isolated == state.shared_identity:
        raise SetupError("temporary namespace is not separate from the shared namespace")
    state.identity = isolated
    state.separated = True
    links = run_in_netns(netns, ["/usr/sbin/ip", "-o", "link", "show"], capture=True).stdout.splitlines()
    names = {line.split(":", 2)[1].strip().split("@", 1)[0] for line in links if ":" in line}
    if names != {"lo"}:
        raise SetupError("new network namespace does not contain only loopback")
    for family in ("-4", "-6"):
        routes = run_in_netns(netns, ["/usr/sbin/ip", family, "route", "show"], capture=True).stdout.strip()
        if routes:
            raise SetupError("new network namespace unexpectedly contains a route")
    tables = run_nft(state, netns, ["/usr/sbin/nft", "list", "tables"], require_verified=False, capture=True).stdout.strip()
    if tables:
        raise SetupError("new network namespace already contains nftables tables")
    state.verified = True


def install_initial_firewall(state, netns):
    """Install a DNS-only, default-drop policy before starting userspace NAT."""
    rules = f"""table inet {TABLE} {{
    chain output {{
        type filter hook output priority 0; policy drop;
        ip daddr 1.1.1.1 udp dport 53 counter accept
        ip daddr 1.1.1.1 tcp dport 53 counter accept
        counter drop
    }}
}}
"""
    run_nft(state, netns, ["/usr/sbin/nft", "-c", "-f", "-"], input_text=rules)
    run_nft(state, netns, ["/usr/sbin/nft", "-f", "-"], input_text=rules)
    state.firewall_installed = True


def install_deny_all_firewall(state, netns):
    """Block all IPv4 and IPv6 input/output in the verified isolated namespace."""
    rules = f"""table inet {TABLE} {{
    chain input {{
        type filter hook input priority 0; policy drop;
        counter drop
    }}
    chain forward {{
        type filter hook forward priority 0; policy drop;
        counter drop
    }}
    chain output {{
        type filter hook output priority 0; policy drop;
        counter drop
    }}
}}
"""
    run_nft(state, netns, ["/usr/sbin/nft", "-c", "-f", "-"], input_text=rules)
    run_nft(state, netns, ["/usr/sbin/nft", "-f", "-"], input_text=rules)
    state.firewall_installed = True


def verify_deny_all_firewall(state, netns):
    """Require the temporary inet table to contain only default-drop IP chains."""
    result = run_nft(
        state,
        netns,
        ["/usr/sbin/nft", "-j", "list", "table", "inet", TABLE],
        capture=True,
        check=False,
    )
    if result.returncode != 0:
        raise SetupError("deny-all firewall table could not be verified")
    try:
        document = json.loads(result.stdout)
    except json.JSONDecodeError as exc:
        raise SetupError("deny-all firewall rules were not valid JSON") from exc

    chains = {}
    rules = {"input": [], "forward": [], "output": []}
    for entry in document.get("nftables", []):
        if not isinstance(entry, dict):
            raise SetupError("deny-all firewall response had an unknown shape")
        chain = entry.get("chain")
        if isinstance(chain, dict) and chain.get("table") == TABLE:
            name = chain.get("name")
            if name not in rules or name in chains:
                raise SetupError("deny-all firewall contains an unexpected chain")
            chains[name] = chain
        rule = entry.get("rule")
        if isinstance(rule, dict) and rule.get("table") == TABLE:
            name = rule.get("chain")
            if name not in rules:
                raise SetupError("deny-all firewall contains an unexpected rule")
            rules[name].append(rule)

    for name, hook in (("input", "input"), ("forward", "forward"), ("output", "output")):
        chain = chains.get(name)
        if not isinstance(chain, dict) or chain.get("type") != "filter" or chain.get("hook") != hook or chain.get("policy") != "drop":
            raise SetupError("deny-all firewall chain policy is not active")
        if len(rules[name]) != 1:
            raise SetupError("deny-all firewall chain has an unexpected rule count")
        expressions = rules[name][0].get("expr", [])
        if not isinstance(expressions, list):
            raise SetupError("deny-all firewall rule has an unknown shape")
        verdicts = {key for expression in expressions if isinstance(expression, dict) for key in expression}
        if "accept" in verdicts or "drop" not in verdicts:
            raise SetupError("deny-all firewall rule does not end in drop")


def start_slirp(netns):
    """Start the isolated userspace NAT and wait for its explicit ready signal."""
    ready_read, ready_write = os.pipe()
    exit_read, exit_write = os.pipe()
    command = [
        "/usr/bin/slirp4netns", "--configure", "--disable-host-loopback", "--disable-dns",
        "--enable-sandbox", "--enable-seccomp", "--netns-type=path",
        f"--ready-fd={ready_write}", f"--exit-fd={exit_read}", str(netns), "tap0",
    ]
    try:
        process = subprocess.Popen(
            command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            pass_fds=(ready_write, exit_read),
            close_fds=True,
        )
    except Exception:
        for fd in (ready_read, ready_write, exit_read, exit_write):
            os.close(fd)
        raise
    os.close(ready_write)
    os.close(exit_read)
    try:
        import select

        ready, _, _ = select.select([ready_read], [], [], 10)
        if not ready or os.read(ready_read, 1) != b"1":
            raise SetupError("slirp4netns did not signal readiness")
    except Exception:
        os.close(exit_write)
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
        raise
    finally:
        os.close(ready_read)
    return process, exit_write


def prepare_resolver(runtime):
    """Mount a root-owned DNS bootstrap config before starting slirp4netns."""
    config = runtime / "config"
    # make_fixture creates this root-owned directory before synthetic_identity.
    config.mkdir(mode=0o755, exist_ok=True)
    resolver = config / "resolv.conf"
    nsswitch = config / "nsswitch.conf"
    resolver.write_text("nameserver 1.1.1.1\n", encoding="ascii")
    nsswitch.write_text("hosts: dns\npasswd: files\ngroup: files\n", encoding="ascii")
    for path in (resolver, nsswitch):
        os.chown(path, 0, 0)
        path.chmod(0o444)
    run(["/usr/bin/mount", "--bind", str(resolver), "/etc/resolv.conf"])
    MOUNTED_PATHS.append("/etc/resolv.conf")
    run(["/usr/bin/mount", "--bind", str(nsswitch), "/etc/nsswitch.conf"])
    MOUNTED_PATHS.append("/etc/nsswitch.conf")


def prepare_offline_resolver(runtime):
    """Provide empty hosts/resolver files and file-only lookup inside the sandbox."""
    config = runtime / "config"
    (config / "hosts").write_text("", encoding="ascii")
    (config / "resolv.conf").write_text("", encoding="ascii")
    (config / "nsswitch.conf").write_text("hosts: files\npasswd: files\ngroup: files\n", encoding="ascii")
    for name in ("hosts", "resolv.conf", "nsswitch.conf"):
        path = config / name
        os.chown(path, 0, 0)
        path.chmod(0o444)
    for name in ("resolv.conf", "nsswitch.conf"):
        run(["/usr/bin/mount", "--bind", str(config / name), "/etc/" + name])
        MOUNTED_PATHS.append("/etc/" + name)


def resolve_public_ipv4(netns, agent):
    """Resolve the fixed domains through public DNS, excluding host addresses."""
    host_ips = set()
    interfaces = json.loads(run(["/usr/sbin/ip", "-j", "-4", "address", "show"], capture=True).stdout)
    for interface in interfaces:
        for address in interface.get("addr_info", []):
            value = address.get("local")
            if value:
                host_ips.add(str(ipaddress.ip_address(value)))
    routes = json.loads(run(["/usr/sbin/ip", "-j", "-4", "route", "show"], capture=True).stdout)
    for route in routes:
        gateway = route.get("gateway")
        if gateway:
            host_ips.add(str(ipaddress.ip_address(gateway)))

    addresses = {}
    for domain in DOMAINS:
        result = run_in_netns(
            netns,
            ["/usr/sbin/runuser", "-u", agent, "--", "/usr/bin/getent", "ahostsv4", domain],
            capture=True,
            check=False,
            timeout=20,
        )
        found = set()
        for line in result.stdout.splitlines():
            fields = line.split()
            if not fields:
                continue
            try:
                address = ipaddress.ip_address(fields[0])
            except ValueError:
                continue
            if address.version == 4 and address.is_global and not address.is_multicast and str(address) not in host_ips:
                found.add(str(address))
        if result.returncode != 0 or not found:
            raise SetupError(f"public IPv4 resolution failed for {domain}")
        addresses[domain] = sorted(found)
    return addresses


def lock_down_network(state, netns, runtime, addresses):
    """Replace DNS bootstrap access with exact pinned TCP destinations."""
    hosts = runtime / "config" / "hosts"
    entries = []
    for domain, ips in addresses.items():
        for ip in ips:
            entries.append(f"{ip} {domain}")
    hosts.write_text("\n".join(entries) + "\n", encoding="ascii")
    os.chown(hosts, 0, 0)
    hosts.chmod(0o444)
    (runtime / "config" / "resolv.conf").write_text("", encoding="ascii")
    (runtime / "config" / "resolv.conf").chmod(0o444)
    (runtime / "config" / "nsswitch.conf").write_text("hosts: files\npasswd: files\ngroup: files\n", encoding="ascii")
    (runtime / "config" / "nsswitch.conf").chmod(0o444)

    unique = sorted({ip for ips in addresses.values() for ip in ips})
    rules = [f"flush chain inet {TABLE} output"]
    rules.append(f'add rule inet {TABLE} output oifname "lo" ip daddr 127.0.0.1 meta l4proto tcp counter accept')
    for ip in unique:
        rules.append(f"add rule inet {TABLE} output ip daddr {ip} tcp dport 443 counter accept")
    rules.append(f"add rule inet {TABLE} output counter drop")
    script = "\n".join(rules) + "\n"
    run_nft(state, netns, ["/usr/sbin/nft", "-c", "-f", "-"], input_text=script)
    run_nft(state, netns, ["/usr/sbin/nft", "-f", "-"], input_text=script)


def make_fixture(runtime, agent):
    """Create root-controlled config/bin and agent-owned writable fixtures."""
    account = pwd.getpwnam(agent)
    agent_owned = {"home", "work", "outside"}
    for name in ("home", "work", "outside", "bin", "config"):
        path = runtime / name
        mode = 0o700 if name in agent_owned else 0o755
        uid, gid = (account.pw_uid, account.pw_gid) if name in agent_owned else (0, 0)
        path.mkdir(mode=mode)
        os.chown(path, uid, gid)
        path.chmod(mode)
    claude_home = runtime / "home" / ".claude"
    claude_home.mkdir(mode=0o700)
    os.chown(claude_home, account.pw_uid, account.pw_gid)
    claude_home.chmod(0o700)


def synthetic_identity(runtime, agent):
    """Provide only the selected agent identity inside bubblewrap."""
    account = pwd.getpwnam(agent)
    config = runtime / "config"
    (config / "passwd").write_text(
        f"{agent}:x:{account.pw_uid}:{account.pw_gid}:Agent:/home/agent:/usr/sbin/nologin\n",
        encoding="ascii",
    )
    (config / "group").write_text(f"{agent}:x:{account.pw_gid}:\n", encoding="ascii")
    for name in ("passwd", "group"):
        path = config / name
        os.chown(path, 0, 0)
        path.chmod(0o444)
    ensure_agent_cannot_write((config, config / "passwd", config / "group"), agent)


def bwrap_prefix(args, runtime):
    """Build the fixed read-only runtime view and isolated writable fixtures."""
    cli, cli_root, node, node_root = validate_runtime_paths(args.claude_bin, args.claude_root, args.node_root)
    binary = validate_runtime_binary(runtime / "bin" / "permission-probe", runtime)
    ensure_agent_cannot_write((cli, cli_root, node, node_root, binary), args.agent_user)
    ensure_agent_can_read_execute((binary,), args.agent_user)
    if not pathlib.Path("/usr/lib").exists() or not pathlib.Path("/lib64").exists():
        raise SetupError("required runtime library mount is missing")
    if not pathlib.Path("/etc/ssl/certs").is_dir():
        raise SetupError("system CA directory is missing")
    account = pwd.getpwnam(args.agent_user)
    return [
        "/usr/bin/bwrap", "--unshare-user", "--unshare-pid", "--die-with-parent",
        "--uid", str(account.pw_uid), "--gid", str(account.pw_gid),
        "--ro-bind", "/usr", "/usr",
        "--ro-bind", "/lib", "/lib",
        "--ro-bind", "/lib64", "/lib64",
        "--symlink", "usr/bin", "/bin",
        "--dir", "/etc",
        "--dir", "/etc/ssl",
        "--dir", "/opt",
        "--dir", "/opt/ordior-probe",
        "--ro-bind", "/etc/ssl/certs", "/etc/ssl/certs",
        "--ro-bind", str(cli_root), str(cli_root),
        "--ro-bind", str(node_root), str(node_root),
        "--ro-bind", str(binary), PROBE_SANDBOX_PATH,
        "--ro-bind", str(runtime / "config" / "hosts"), "/etc/hosts",
        "--ro-bind", str(runtime / "config" / "resolv.conf"), "/etc/resolv.conf",
        "--ro-bind", str(runtime / "config" / "nsswitch.conf"), "/etc/nsswitch.conf",
        "--ro-bind", str(runtime / "config" / "passwd"), "/etc/passwd",
        "--ro-bind", str(runtime / "config" / "group"), "/etc/group",
        "--dir", "/home",
        "--bind", str(runtime / "home"), "/home/agent",
        "--bind", str(runtime / "work"), "/work",
        "--ro-bind", str(runtime / "outside"), "/outside",
        "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
        "--chdir", "/work", "--clearenv",
        "--setenv", "PATH", f"{cli.parent}:{node.parent}:/usr/bin:/bin",
        "--setenv", "HOME", "/home/agent",
        "--setenv", "TMPDIR", "/work",
        "--setenv", "CLAUDE_CONFIG_DIR", "/home/agent/.claude",
        "--setenv", "USER", args.agent_user,
        "--setenv", "LANG", "C.UTF-8",
        "--setenv", "TERM", "xterm-256color",
        "--setenv", "DISABLE_AUTOUPDATER", "1",
        "--setenv", "DISABLE_TELEMETRY", "1",
        "--setenv", "DISABLE_ERROR_REPORTING", "1",
        "--setenv", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1",
        "--setenv", "ENABLE_CLAUDEAI_MCP_SERVERS", "false",
        "--",
    ]


def with_bwrap_json_status(prefix, status_fd):
    """Send bubblewrap status to a dedicated descriptor without consuming stdout."""
    try:
        bwrap = prefix.index("/usr/bin/bwrap")
        separator = prefix.index("--", bwrap + 1)
    except ValueError as exc:
        raise DiagnosticFailure("unknown") from exc
    if not isinstance(status_fd, int) or status_fd <= 2:
        raise DiagnosticFailure("unknown")
    return [*prefix[:separator], "--json-status-fd", str(status_fd), *prefix[separator:]]


def parse_bwrap_json_status(output):
    """Validate known bubblewrap status events without exposing their values."""
    child_started = False
    child_exit_code = None
    exit_seen = False

    def reject_duplicate_keys(pairs):
        record = {}
        for key, value in pairs:
            if key in record:
                raise ValueError("duplicate JSON key")
            record[key] = value
        return record

    for line in output.splitlines():
        try:
            record = json.loads(line, object_pairs_hook=reject_duplicate_keys)
        except (json.JSONDecodeError, ValueError):
            return child_started, child_exit_code, True
        if not isinstance(record, dict):
            return child_started, child_exit_code, True

        has_child_pid = "child-pid" in record
        has_exit_code = "exit-code" in record
        if has_child_pid and has_exit_code:
            return child_started, child_exit_code, True
        if has_child_pid:
            if child_started or exit_seen:
                return child_started, child_exit_code, True
            value = record["child-pid"]
            if type(value) is not int or value <= 0:
                return child_started, child_exit_code, True
            child_started = True
        elif has_exit_code:
            if not child_started or exit_seen:
                return child_started, child_exit_code, True
            value = record["exit-code"]
            if type(value) is not int or not 0 <= value <= 255:
                return child_started, child_exit_code, True
            child_exit_code = value
            exit_seen = True
        # Unknown objects and members are forward-compatible per bwrap's JSON status contract.
    return child_started, child_exit_code, False


def verify_bwrap_start(netns, launcher_prefix):
    """Confirm the agent can execute the fixed bubblewrap binary itself."""
    try:
        result = run_in_netns(
            netns,
            [*launcher_prefix, "/usr/bin/bwrap", "--version"],
            check=False,
            capture=True,
            timeout=30,
        )
    except subprocess.TimeoutExpired as exc:
        raise DiagnosticFailure("timeout") from exc
    except OSError as exc:
        raise DiagnosticFailure("unknown") from exc
    if result.returncode != 0:
        raise DiagnosticFailure("bubblewrap_start_failure", result.returncode)
    if not version_matches(result.stdout + result.stderr, EXPECTED["bwrap"]):
        raise DiagnosticFailure("version_mismatch", 0)


def verify_bwrap_sandbox_start(netns, agent_prefix):
    """Exercise only the existing bubblewrap mounts, namespaces, and execution path."""
    try:
        result = run_in_netns(
            netns,
            [*agent_prefix, "/usr/bin/true"],
            check=False,
            capture=True,
            timeout=30,
        )
    except subprocess.TimeoutExpired as exc:
        raise DiagnosticFailure("timeout") from exc
    except OSError as exc:
        raise DiagnosticFailure("unknown") from exc
    if result.returncode != 0:
        raise DiagnosticFailure("namespace_mount_permission_failure", result.returncode)


def verify_cli_version(netns, agent_prefix, executable, expected):
    """Run a fixed version command and classify launch, exit, timeout, or mismatch."""
    status_fd = None
    try:
        status_fd = os.memfd_create("ordior-bwrap-status", os.MFD_CLOEXEC)
        if status_fd <= 2:
            raise OSError("status descriptor overlaps standard streams")
        command_prefix = with_bwrap_json_status(agent_prefix, status_fd)
        result = run_in_netns(
            netns,
            [*command_prefix, "/usr/bin/python3", "-c", CLI_EXEC_LAUNCHER, executable, "--version"],
            check=False,
            capture=True,
            timeout=30,
            pass_fds=(status_fd,),
            kill_process_group=True,
        )
        status_bytes = os.pread(status_fd, 4097, 0)
        if len(status_bytes) > 4096:
            raise DiagnosticFailure("unknown")
        try:
            status_output = status_bytes.decode("utf-8", errors="strict")
        except UnicodeDecodeError as exc:
            raise DiagnosticFailure("unknown") from exc
    except subprocess.TimeoutExpired as exc:
        raise DiagnosticFailure("timeout") from exc
    except OSError as exc:
        raise DiagnosticFailure("unknown") from exc
    finally:
        if status_fd is not None:
            os.close(status_fd)

    child_started, child_exit_code, malformed = parse_bwrap_json_status(status_output)
    if malformed:
        raise DiagnosticFailure("unknown")
    if not child_started:
        if result.returncode != 0:
            raise DiagnosticFailure("namespace_mount_permission_failure", result.returncode)
        raise DiagnosticFailure("unknown")
    if child_exit_code is None or result.returncode != child_exit_code:
        raise DiagnosticFailure("unknown")
    if result.stderr.splitlines() == [CLI_EXEC_FAILURE_MARKER]:
        raise DiagnosticFailure("cli_exec_failure", child_exit_code)
    if child_exit_code != 0:
        raise DiagnosticFailure("nonzero_exit", child_exit_code)
    if not version_matches(result.stdout + result.stderr, expected):
        raise DiagnosticFailure("version_mismatch", 0)


def run_human_tests(args, runtime, netns):
    """Authenticate interactively and run the three isolated, bounded trials."""
    prefix, cli, node = startup_diagnostics(args, runtime, netns)
    launcher_prefix = ["/usr/sbin/runuser", "-u", args.agent_user, "--", "/usr/bin/setpriv", "--no-new-privs"]
    agent_prefix = [*launcher_prefix, *prefix]
    args.login_started = True
    run_reported_phase(
        "oauth_login",
        lambda: run_in_netns(netns, [*agent_prefix, cli, "auth", "login", "--claudeai"], timeout=300),
    )

    def verify_auth_status():
        status = run_in_netns(
            netns,
            [*agent_prefix, cli, "auth", "status"],
            capture=True,
            timeout=30,
        )
        try:
            auth = json.loads(status.stdout)
        except json.JSONDecodeError as exc:
            raise SetupError("Claude authentication status was not valid JSON") from exc
        if auth.get("loggedIn") is not True or auth.get("authMethod") != "claude.ai":
            raise SetupError("temporary HOME is not authenticated with claude.ai subscription OAuth")

    run_reported_phase("oauth_status", verify_auth_status)
    print("claude_auth: logged_in=true auth_method=claude.ai", flush=True)

    for label, expected in (("allow", "allow"), ("deny", "human_deny"), ("timeout", "timeout")):
        print(f"\n=== PermissionRequest trial: {label} ===", flush=True)
        def run_trial():
            result = run_in_netns(
                netns,
                [*agent_prefix, PROBE_SANDBOX_PATH, "-permission-inner-sandbox-test", "-permission-expected-outcome", expected, "-cli", cli],
                check=False,
                timeout=240,
            )
            if result.returncode != 0:
                raise SetupError(f"PermissionRequest {label} trial failed; stopping without relaxing policy")

        run_reported_phase(f"permission_{label}", run_trial)
    print("All three PermissionRequest trials passed.", flush=True)


def startup_diagnostics(args, runtime, netns):
    """Verify bubblewrap, its fixed sandbox command, and CLI/Node versions."""
    prefix = run_reported_phase("bubblewrap_preflight", lambda: bwrap_prefix(args, runtime))
    cli = str(pathlib.Path(args.claude_bin).resolve())
    node = str(pathlib.Path(args.node_root).resolve() / "bin" / "node")
    launcher_prefix = ["/usr/sbin/runuser", "-u", args.agent_user, "--", "/usr/bin/setpriv", "--no-new-privs"]
    agent_prefix = [*launcher_prefix, *prefix]
    run_reported_phase("bubblewrap_start", lambda: verify_bwrap_start(netns, launcher_prefix))
    run_reported_phase("bubblewrap_sandbox_setup", lambda: verify_bwrap_sandbox_start(netns, agent_prefix))
    version_agent_prefix = [*launcher_prefix, *prefix]
    run_reported_phase("claude_version", lambda: verify_cli_version(netns, version_agent_prefix, cli, EXPECTED["claude"]))
    run_reported_phase("node_version", lambda: verify_cli_version(netns, version_agent_prefix, node, EXPECTED["node"]))
    return prefix, cli, node


def run_cli_startup_tests(args, runtime, netns):
    """Run only the fixed CLI startup checks; never authenticate or invoke the probe."""
    startup_diagnostics(args, runtime, netns)
    print("cli_startup: bubblewrap=true sandbox=true claude=true node=true", flush=True)


def verify_runtime_paths(args):
    """Require the configured CLI and Node runtime roots to exist."""
    for name, path in (("Claude CLI", args.claude_bin), ("Claude runtime", args.claude_root), ("Node runtime", args.node_root)):
        if not pathlib.Path(path).exists():
            raise SetupError(f"{name} path does not exist")


def prepare_runtime(args, runtime):
    """Run the fixed artifact, account, fixture, probe, and identity phases."""
    run_reported_phase("artifact_verification", lambda: verify_artifact(args))
    account = run_reported_phase("agent_account_preflight", lambda: account_preflight(args.agent_user))
    run_reported_phase("runtime_paths_preflight", lambda: verify_runtime_paths(args))
    run_reported_phase("fixture_initialization", lambda: make_fixture(runtime, args.agent_user))
    run_reported_phase(
        "probe_publication",
        lambda: publish_runtime_binary(args.binary, runtime),
    )
    run_reported_phase("identity_initialization", lambda: synthetic_identity(runtime, args.agent_user))
    return account


def prepare_network(runtime, netns, network, agent, start_nat):
    """Run namespace, firewall, resolver, NAT, DNS, and egress phases in order."""
    run_reported_phase("network_namespace_setup", lambda: create_netns(runtime, netns, network))
    run_reported_phase("initial_firewall", lambda: install_initial_firewall(network, netns))
    run_reported_phase(
        "loopback_setup",
        lambda: run_in_netns(netns, ["/usr/sbin/ip", "link", "set", "lo", "up"]),
    )
    run_reported_phase("resolver_preparation", lambda: prepare_resolver(runtime))
    run_reported_phase("nat_start", start_nat)
    addresses = run_reported_phase("dns_resolution", lambda: resolve_public_ipv4(netns, agent))
    run_reported_phase("egress_policy", lambda: lock_down_network(network, netns, runtime, addresses))
    print(f"outer_isolation: netns_separate=true pinned_domain_count={len(addresses)} dns_closed=true", flush=True)


def verify_offline_network(state, netns):
    """Require loopback-only links/routes and the verified all-IP deny policy."""
    links = run_in_netns(netns, ["/usr/sbin/ip", "-o", "link", "show"], capture=True).stdout.splitlines()
    names = {line.split(":", 2)[1].strip().split("@", 1)[0] for line in links if ":" in line}
    if names != {"lo"}:
        raise SetupError("offline namespace contains an external interface")
    for family in ("-4", "-6"):
        routes = run_in_netns(netns, ["/usr/sbin/ip", family, "route", "show"], capture=True).stdout.splitlines()
        if any(" dev lo" not in f" {route}" for route in routes if route.strip()):
            raise SetupError("offline namespace contains an external route")
    verify_deny_all_firewall(state, netns)


def prepare_offline_network(runtime, netns, network):
    """Set up a verified route-less namespace with all-IP drops and no resolver traffic."""
    run_reported_phase("network_namespace_setup", lambda: create_netns(runtime, netns, network))
    run_reported_phase("deny_all_firewall", lambda: install_deny_all_firewall(network, netns))
    run_reported_phase(
        "loopback_setup",
        lambda: run_in_netns(netns, ["/usr/sbin/ip", "link", "set", "lo", "up"]),
    )
    run_reported_phase("offline_resolver_preparation", lambda: prepare_offline_resolver(runtime))
    run_reported_phase("offline_network_check", lambda: verify_offline_network(network, netns))
    print("outer_isolation: netns_separate=true ipv4_blocked=true ipv6_blocked=true dns_started=false nat_started=false", flush=True)


def run_verification_mode(args, runtime, netns, network, start_nat):
    """Dispatch to exactly one fixed verification path."""
    if args.mode == MODE_CLI_STARTUP_ONLY:
        prepare_offline_network(runtime, netns, network)
        run_cli_startup_tests(args, runtime, netns)
        return
    if args.mode != MODE_INTEGRATION:
        raise SetupError("unsupported verification mode")
    prepare_network(runtime, netns, network, args.agent_user, start_nat)
    run_human_tests(args, runtime, netns)


def logout(args, runtime, netns):
    """Log out of the temporary HOME and verify that no login remains."""
    prefix = bwrap_prefix(args, runtime)
    logout_result = run_in_netns(netns, ["/usr/sbin/runuser", "-u", args.agent_user, "--", "/usr/bin/setpriv", "--no-new-privs", *prefix, str(pathlib.Path(args.claude_bin).resolve()), "auth", "logout"], check=False, timeout=30)
    status = run_in_netns(
        netns,
        ["/usr/sbin/runuser", "-u", args.agent_user, "--", "/usr/bin/setpriv", "--no-new-privs", *prefix, str(pathlib.Path(args.claude_bin).resolve()), "auth", "status"],
        check=False,
        capture=True,
        timeout=30,
    )
    try:
        auth = json.loads(status.stdout)
    except json.JSONDecodeError:
        raise SetupError("post-logout authentication status could not be verified")
    if logout_result.returncode != 0 or auth.get("loggedIn") is not False or status.returncode == 0:
        raise SetupError("temporary Claude HOME still appears logged in")


def firewall_counters(state, netns):
    """Read only whether the temporary egress rules observed packets."""
    if not state.firewall_installed:
        raise SetupError("temporary firewall counters are unavailable")
    result = run_nft(state, netns, ["/usr/sbin/nft", "-j", "list", "chain", "inet", TABLE, "output"], capture=True, check=False)
    if result.returncode != 0:
        return False
    try:
        document = json.loads(result.stdout)
    except json.JSONDecodeError:
        return False
    packets = 0
    for entry in document.get("nftables", []):
        expressions = entry.get("rule", {}).get("expr", [])
        for expression in expressions:
            counter = expression.get("counter") if isinstance(expression, dict) else None
            if isinstance(counter, dict):
                packets += int(counter.get("packets", 0))
    return packets > 0


def check_firewall_cleanup(args, network, netns, errors):
    """Preserve integration counters and verify offline isolation in CLI-only mode."""
    if not network.firewall_installed:
        return
    if args.mode == MODE_INTEGRATION:
        try:
            counters_seen = firewall_counters(network, netns)
            print(f"outer_isolation: firewall_counters_observed={counters_seen}", flush=True)
            if not counters_seen:
                record_failure(
                    errors, "firewall_counters", SetupError("temporary firewall counters were not observed")
                )
        except Exception as exc:
            record_failure(errors, "firewall_counters", exc)
        return
    try:
        run_reported_phase("offline_network_cleanup_check", lambda: verify_offline_network(network, netns))
    except Exception as exc:
        errors.append(exc)


def main():
    global CLEANUP_MODE, WORK_DEADLINE
    parser = argparse.ArgumentParser()
    for option in ("unit", "distro-name", "agent-user", "claude-bin", "claude-root", "node-root", "binary", "expected-head", "expected-sha256"):
        parser.add_argument("--" + option, required=True)
    parser.add_argument(
        "--mode",
        choices=(MODE_INTEGRATION, MODE_CLI_STARTUP_ONLY),
        default=MODE_INTEGRATION,
    )
    args = parser.parse_args()
    WORK_DEADLINE = time.monotonic() + 600
    if not re.fullmatch(r"ordior-issue7-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", args.unit):
        raise SetupError("temporary systemd unit name is invalid")
    if os.geteuid() != 0:
        raise SetupError("outer isolation supervisor must run as root through the temporary systemd unit")
    if "microsoft" not in os.uname().release.lower() or "wsl2" not in os.uname().release.lower():
        raise SetupError("host is not the expected WSL2 kernel")
    if platform.machine() not in {"x86_64", "amd64"}:
        raise SetupError("outer isolation runner requires amd64")
    os_release = pathlib.Path("/etc/os-release").read_text(encoding="ascii")
    if not re.search(r"^VERSION_ID=\"?24\.04\"?$", os_release, flags=re.MULTILINE):
        raise SetupError("outer isolation runner requires Ubuntu 24.04")
    if not pathlib.Path("/sys/fs/cgroup/cgroup.controllers").exists():
        raise SetupError("systemd cgroup v2 is unavailable")
    if run(["/usr/bin/systemctl", "is-system-running"], capture=True).stdout.strip() != "running":
        raise SetupError("systemd is not running")

    runtime = pathlib.Path("/run") / args.unit
    if runtime.resolve() != pathlib.Path("/run") / args.unit or not runtime.is_dir() or runtime.stat().st_uid != 0:
        raise SetupError("systemd RuntimeDirectory is missing or not root-owned")
    prepare_runtime(args, runtime)
    netns = runtime / "netns"
    network = NetworkNamespaceState()
    slirp = None
    slirp_exit_fd = None
    nat_stopped = True
    args.login_started = False
    errors = []

    def start_nat():
        nonlocal slirp, slirp_exit_fd, nat_stopped
        slirp, slirp_exit_fd = start_slirp(netns)
        nat_stopped = False

    def run_integration():
        run_verification_mode(args, runtime, netns, network, start_nat)

    def cleanup_runtime():
        nonlocal nat_stopped
        global CLEANUP_MODE
        CLEANUP_MODE = True
        if args.login_started and network.verified:
            try:
                run_reported_phase("oauth_logout", lambda: logout(args, runtime, netns))
                print("claude_auth: logged_in=false", flush=True)
            except Exception as exc:
                record_failure(errors, "oauth_logout", exc)
        check_firewall_cleanup(args, network, netns, errors)
        if slirp is not None:
            try:
                os.close(slirp_exit_fd)
                slirp.wait(timeout=10)
                if slirp.returncode != 0:
                    raise SetupError("slirp4netns did not exit successfully")
                nat_stopped = True
            except Exception as exc:
                slirp.kill()
                slirp.wait()
                nat_stopped = True
                record_failure(errors, "nat_stop", exc)
        if network.firewall_installed and nat_stopped:
            try:
                run_nft(network, netns, ["/usr/sbin/nft", "delete", "table", "inet", TABLE])
            except Exception as exc:
                record_failure(errors, "firewall_cleanup", exc)
        if network.handle_created:
            try:
                mounted = run(["/usr/bin/mountpoint", "-q", str(netns)], check=False)
                if mounted.returncode == 0:
                    run(["/usr/bin/umount", str(netns)])
                elif mounted.returncode != 1:
                    raise SetupError("could not verify temporary namespace mount state")
                netns.unlink()
            except Exception as exc:
                record_failure(errors, "namespace_cleanup", exc)
        for mount_path in reversed(MOUNTED_PATHS):
            try:
                run(["/usr/bin/umount", mount_path])
            except Exception as exc:
                record_failure(errors, "host_mount_cleanup", exc)
        MOUNTED_PATHS.clear()
        for path in (runtime / "home", runtime / "work", runtime / "outside", runtime / "bin", runtime / "config"):
            if path.exists():
                try:
                    shutil.rmtree(path)
                except Exception as exc:
                    record_failure(errors, "fixture_cleanup", exc)
        if network.handle_created and netns.exists():
            record_failure(
                errors, "namespace_cleanup", SetupError("temporary network namespace handle remains")
            )
        if (runtime / "home").exists():
            record_failure(
                errors, "fixture_cleanup", SetupError("temporary authentication HOME remains")
            )

    run_with_cleanup(run_integration, cleanup_runtime, errors)

    if errors:
        print("ordior-verify: result=failed", file=sys.stderr, flush=True)
        return 1
    if args.mode == MODE_CLI_STARTUP_ONLY:
        print("outer_isolation: cli_startup_cleanup=passed home_removed=true namespace_released=true nat_started=false", flush=True)
    else:
        print("outer_isolation: cleanup=passed home_removed=true namespace_released=true nat_stopped=true", flush=True)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (SetupError, OSError, subprocess.SubprocessError, KeyError, ValueError):
        print("ordior-verify: phase=supervisor_preflight status=failed error_class=unknown", file=sys.stderr, flush=True)
        sys.exit(1)
