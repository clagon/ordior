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
TABLE = "ordior_egress"
MOUNTED_PATHS = []
WORK_DEADLINE = None
CLEANUP_MODE = False


class SetupError(RuntimeError):
    """An isolation precondition or cleanup operation failed."""


def run(command, *, input_text=None, check=True, capture=False, timeout=30):
    """Run one fixed argument vector and keep command output out of logs."""
    if WORK_DEADLINE is not None and not CLEANUP_MODE:
        remaining = WORK_DEADLINE - time.monotonic()
        if remaining <= 0:
            raise SetupError("600-second work budget exhausted; cleanup reserve remains")
        timeout = min(timeout, remaining)
    result = subprocess.run(
        command,
        input=input_text,
        text=True,
        check=False,
        stdout=subprocess.PIPE if capture else None,
        stderr=subprocess.PIPE if capture else None,
        timeout=timeout,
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
    ps = run(["/usr/bin/ps", "-u", user, "-o", "pid="], capture=True)
    if ps.stdout.strip():
        raise SetupError("agent UID already has a running process")
    supervisor = pathlib.Path(__file__).resolve(strict=True)
    for path in (supervisor, *supervisor.parents):
        readable = run(["/usr/sbin/runuser", "-u", user, "--", "/usr/bin/test", "-r", str(path)], check=False)
        if readable.returncode != 0:
            raise SetupError("agent UID cannot read the root supervisor path")
        writable = run(["/usr/sbin/runuser", "-u", user, "--", "/usr/bin/test", "-w", str(path)], check=False)
        if writable.returncode == 0:
            raise SetupError("agent UID can modify the root supervisor path")
    if not pathlib.Path("/dev/net/tun").exists():
        raise SetupError("/dev/net/tun is unavailable")
    for command in (
        "/usr/bin/bwrap", "/usr/sbin/nft", "/usr/bin/nsenter", "/usr/bin/unshare",
        "/usr/bin/slirp4netns", "/usr/bin/socat", "/usr/bin/getent", "/usr/sbin/runuser",
        "/usr/bin/setpriv", "/usr/bin/mount", "/usr/bin/umount", "/usr/bin/mountpoint",
        "/usr/bin/ip", "/usr/bin/readlink", "/usr/bin/sha256sum", "/usr/bin/ps",
        "/usr/bin/git", "/usr/bin/systemctl", "/usr/bin/python3",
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
    if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o555:
        raise SetupError("published binary must be a regular 0555 file")
    digest = hashlib.sha256(binary.read_bytes()).hexdigest()
    if digest != args.expected_sha256:
        raise SetupError("published binary SHA-256 mismatch")
    if not re.fullmatch(r"[0-9a-f]{40}", args.expected_head):
        raise SetupError("expected source head is not a full commit SHA")
    if not re.fullmatch(r"[0-9a-f]{64}", args.expected_sha256):
        raise SetupError("expected binary digest is not a SHA-256")
    for path in (binary, *binary.parents):
        writable = run(["/usr/sbin/runuser", "-u", args.agent_user, "--", "/usr/bin/test", "-w", str(path)], check=False)
        if writable.returncode == 0:
            raise SetupError("agent UID can modify the published binary path")
    repo = pathlib.Path(__file__).resolve().parents[2]
    head = run(["/usr/bin/git", "-C", str(repo), "rev-parse", "HEAD"], capture=True).stdout.strip()
    dirty = run(["/usr/bin/git", "-C", str(repo), "status", "--porcelain"], capture=True).stdout.strip()
    if head != args.expected_head or dirty:
        raise SetupError("source checkout is dirty or does not match the published binary head")


def run_in_netns(netns, command, *, input_text=None, check=True, capture=False, timeout=30):
    """Run one fixed command in this temporary network namespace."""
    return run(
        ["/usr/bin/nsenter", f"--net={netns}", "--", *command],
        input_text=input_text,
        check=check,
        capture=capture,
        timeout=timeout,
    )


def read_network_identity(netns):
    """Read only a namespace equality token; callers never log its value."""
    result = run_in_netns(netns, ["/usr/bin/readlink", "/proc/self/ns/net"], capture=True)
    return result.stdout.strip()


def create_netns(runtime, netns):
    """Create a root-owned persistent namespace after checking shared isolation."""
    shared = os.readlink("/proc/self/ns/net")
    netns.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
    run(["/usr/bin/unshare", f"--net={netns}", "/usr/bin/true"])
    if netns.stat().st_uid != 0:
        raise SetupError("network namespace handle is not root-owned")
    isolated = read_network_identity(netns)
    if isolated == shared:
        raise SetupError("temporary namespace is not separate from the shared namespace")
    links = run_in_netns(netns, ["/usr/sbin/ip", "-o", "link", "show"], capture=True).stdout.splitlines()
    names = {line.split(":", 2)[1].strip().split("@", 1)[0] for line in links if ":" in line}
    if names != {"lo"}:
        raise SetupError("new network namespace does not contain only loopback")
    for family in ("-4", "-6"):
        routes = run_in_netns(netns, ["/usr/sbin/ip", family, "route", "show"], capture=True).stdout.strip()
        if routes:
            raise SetupError("new network namespace unexpectedly contains a route")
    tables = run_in_netns(netns, ["/usr/sbin/nft", "list", "tables"], capture=True).stdout.strip()
    if tables:
        raise SetupError("new network namespace already contains nftables tables")
    return isolated


def install_initial_firewall(netns):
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
    run_in_netns(netns, ["/usr/sbin/nft", "-c", "-f", "-"], input_text=rules)
    run_in_netns(netns, ["/usr/sbin/nft", "-f", "-"], input_text=rules)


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
            if address.version == 4 and address.is_global and str(address) not in host_ips:
                found.add(str(address))
        if result.returncode != 0 or not found:
            raise SetupError(f"public IPv4 resolution failed for {domain}")
        addresses[domain] = sorted(found)
    return addresses


def lock_down_network(netns, runtime, addresses):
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
    run_in_netns(netns, ["/usr/sbin/nft", "-c", "-f", "-"], input_text=script)
    run_in_netns(netns, ["/usr/sbin/nft", "-f", "-"], input_text=script)


def make_fixture(runtime, agent):
    """Create only the temporary home and synthetic filesystem fixtures."""
    account = pwd.getpwnam(agent)
    for name in ("home", "work", "outside", "bin"):
        path = runtime / name
        path.mkdir(mode=0o700 if name in {"home", "work", "outside"} else 0o755)
        os.chown(path, account.pw_uid if name != "bin" else 0, account.pw_gid if name != "bin" else 0)
        path.chmod(0o700 if name in {"home", "work", "outside"} else 0o755)
    claude_home = runtime / "home" / ".claude"
    claude_home.mkdir(mode=0o700)
    os.chown(claude_home, account.pw_uid, account.pw_gid)
    claude_home.chmod(0o700)


def synthetic_identity(runtime, agent):
    """Provide only the selected agent identity inside bubblewrap."""
    account = pwd.getpwnam(agent)
    (runtime / "config" / "passwd").write_text(
        f"{agent}:x:{account.pw_uid}:{account.pw_gid}:Agent:/home/agent:/usr/sbin/nologin\n",
        encoding="ascii",
    )
    (runtime / "config" / "group").write_text(f"{agent}:x:{account.pw_gid}:\n", encoding="ascii")
    for name in ("passwd", "group"):
        path = runtime / "config" / name
        os.chown(path, 0, 0)
        path.chmod(0o444)


def bwrap_prefix(args, runtime):
    """Build the fixed read-only runtime view and isolated writable fixtures."""
    cli = pathlib.Path(args.claude_bin).resolve(strict=True)
    cli_root = pathlib.Path(args.claude_root).resolve(strict=True)
    node_root = pathlib.Path(args.node_root).resolve(strict=True)
    binary = pathlib.Path(args.binary).resolve(strict=True)
    if cli_root not in cli.parents or node_root not in cli.parents:
        raise SetupError("Claude CLI must be under the supplied runtime roots")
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
        "--ro-bind", "/etc/ssl/certs", "/etc/ssl/certs",
        "--ro-bind", str(cli_root), str(cli_root),
        "--ro-bind", str(node_root), str(node_root),
        "--ro-bind", str(binary), "/usr/local/bin/claude-code-issue7",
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
        "--setenv", "PATH", f"{node_root}/bin:/usr/bin:/bin",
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


def run_human_tests(args, runtime, netns):
    """Authenticate interactively and run the three isolated, bounded trials."""
    prefix = bwrap_prefix(args, runtime)
    cli = str(pathlib.Path(args.claude_bin).resolve())
    node = str(pathlib.Path(args.node_root).resolve() / "bin" / "node")
    agent_prefix = ["/usr/sbin/runuser", "-u", args.agent_user, "--", "/usr/bin/setpriv", "--no-new-privs", *prefix]
    for executable, expected in ((cli, EXPECTED["claude"]), (node, EXPECTED["node"])):
        result = run_in_netns(netns, [*agent_prefix, executable, "--version"], capture=True)
        if not version_matches(result.stdout + result.stderr, expected):
            raise SetupError("unsupported Claude Code or Node.js version inside bubblewrap")
    args.login_started = True
    run_in_netns(netns, [*agent_prefix, cli, "auth", "login", "--claudeai"], timeout=300)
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
    print("claude_auth: logged_in=true auth_method=claude.ai", flush=True)

    for label in ("allow", "deny", "timeout"):
        print(f"\n=== PermissionRequest trial: {label} ===", flush=True)
        result = run_in_netns(
            netns,
            [*agent_prefix, "/usr/local/bin/claude-code-issue7", "-permission-inner-sandbox-test", "-cli", cli],
            check=False,
            timeout=240,
        )
        if result.returncode != 0:
            raise SetupError(f"PermissionRequest {label} trial failed; stopping without relaxing policy")
    print("All three PermissionRequest trials passed.", flush=True)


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


def firewall_counters(netns):
    """Read only whether the temporary egress rules observed packets."""
    result = run_in_netns(netns, ["/usr/sbin/nft", "-j", "list", "chain", "inet", TABLE, "output"], capture=True, check=False)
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


def main():
    global CLEANUP_MODE, WORK_DEADLINE
    parser = argparse.ArgumentParser()
    for option in ("unit", "distro-name", "agent-user", "claude-bin", "claude-root", "node-root", "binary", "expected-head", "expected-sha256"):
        parser.add_argument("--" + option, required=True)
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
    verify_artifact(args)
    account = account_preflight(args.agent_user)
    for name, path in (("Claude CLI", args.claude_bin), ("Claude runtime", args.claude_root), ("Node runtime", args.node_root)):
        if not pathlib.Path(path).exists():
            raise SetupError(f"{name} path does not exist")

    make_fixture(runtime, args.agent_user)
    synthetic_identity(runtime, args.agent_user)
    netns = runtime / "netns"
    slirp = None
    slirp_exit_fd = None
    args.login_started = False
    errors = []
    try:
        create_netns(runtime, netns)
        install_initial_firewall(netns)
        run_in_netns(netns, ["/usr/sbin/ip", "link", "set", "lo", "up"])
        prepare_resolver(runtime)
        slirp, slirp_exit_fd = start_slirp(netns)
        addresses = resolve_public_ipv4(netns, args.agent_user)
        lock_down_network(netns, runtime, addresses)
        print(f"outer_isolation: netns_separate=true pinned_domain_count={len(addresses)} dns_closed=true", flush=True)
        run_human_tests(args, runtime, netns)
    except Exception as exc:  # cleanup must still release this one temporary namespace
        errors.append(exc)
    finally:
        CLEANUP_MODE = True
        if args.login_started and netns.exists():
            try:
                logout(args, runtime, netns)
                print("claude_auth: logged_in=false", flush=True)
            except Exception as exc:
                errors.append(exc)
        counters_seen = False
        if netns.exists():
            try:
                counters_seen = firewall_counters(netns)
                print(f"outer_isolation: firewall_counters_observed={counters_seen}", flush=True)
                if not counters_seen:
                    errors.append(SetupError("temporary firewall counters were not observed"))
            except Exception as exc:
                errors.append(exc)
        if slirp is not None:
            try:
                os.close(slirp_exit_fd)
                slirp.wait(timeout=10)
                if slirp.returncode != 0:
                    raise SetupError("slirp4netns did not exit successfully")
            except Exception as exc:
                slirp.kill()
                slirp.wait()
                errors.append(exc)
        if netns.exists():
            try:
                run_in_netns(netns, ["/usr/sbin/nft", "delete", "table", "inet", TABLE])
            except Exception as exc:
                errors.append(exc)
            try:
                mounted = run(["/usr/bin/mountpoint", "-q", str(netns)], check=False)
                if mounted.returncode == 0:
                    run(["/usr/bin/umount", str(netns)])
                elif mounted.returncode != 1:
                    raise SetupError("could not verify temporary namespace mount state")
                netns.unlink()
            except Exception as exc:
                errors.append(exc)
        for mount_path in reversed(MOUNTED_PATHS):
            try:
                run(["/usr/bin/umount", mount_path])
            except Exception as exc:
                errors.append(exc)
        MOUNTED_PATHS.clear()
        for path in (runtime / "home", runtime / "work", runtime / "outside", runtime / "bin", runtime / "config"):
            if path.exists():
                try:
                    shutil.rmtree(path)
                except Exception as exc:
                    errors.append(exc)
        if netns.exists():
            errors.append(SetupError("temporary network namespace handle remains"))
        if (runtime / "home").exists():
            errors.append(SetupError("temporary authentication HOME remains"))

    if errors:
        for error in errors:
            print(f"ordior-verify: cleanup or test failure: {type(error).__name__}", file=sys.stderr, flush=True)
        return 1
    print("outer_isolation: cleanup=passed home_removed=true namespace_released=true nat_stopped=true", flush=True)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (SetupError, OSError, subprocess.SubprocessError, KeyError, ValueError) as error:
        print(f"ordior-verify: setup failed: {type(error).__name__}", file=sys.stderr, flush=True)
        sys.exit(1)
