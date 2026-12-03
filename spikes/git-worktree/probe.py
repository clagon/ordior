"""Local-only Git worktree and bubblewrap fixtures for Issue #8."""

from __future__ import annotations

import os
import shutil
import subprocess
from dataclasses import dataclass
from pathlib import Path


GIT = shutil.which("git") or "git"
BWRAP = shutil.which("bwrap")
SANDBOX_GIT = shutil.which("git", path="/usr/bin:/bin")


@dataclass(frozen=True)
class Fixture:
    """Paths belonging only to one generated synthetic repository."""

    root: Path
    home: Path
    seed: Path
    bare: Path
    clone: Path
    first: Path
    second: Path
    independent: Path
    common: Path
    first_admin: Path


def git_env(home: Path) -> dict[str, str]:
    """Exclude host Git configuration and credentials from local commands."""

    return {
        "PATH": f"{Path(GIT).parent}:/usr/bin:/bin",
        "HOME": str(home),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_ATTR_NOSYSTEM": "1",
        "GIT_TERMINAL_PROMPT": "0",
        "LC_ALL": "C",
    }


def run_git(home: Path, *args: str, cwd: Path | None = None, check: bool = True) -> subprocess.CompletedProcess[str]:
    """Run Git with only fixture-local identity and configuration."""

    result = subprocess.run(
        [GIT, *args], cwd=cwd, env=git_env(home), text=True, capture_output=True
    )
    if check and result.returncode:
        raise AssertionError(f"git {args!r} failed with exit {result.returncode}")
    return result


def prepare_fixture(root: Path) -> Fixture:
    """Create a bare repository, a clone, and two linked worktrees locally."""

    home = root / "home"
    seed = root / "seed"
    bare = root / "origin.git"
    clone = root / "clone"
    first = root / "worktrees" / "implementation"
    second = root / "worktrees" / "design"
    independent = root / "independent-clone"
    home.mkdir(parents=True)
    seed.mkdir(parents=True)

    run_git(home, "init", "--initial-branch=main", str(seed))
    run_git(home, "-C", str(seed), "config", "user.name", "Issue 8 Fixture")
    run_git(home, "-C", str(seed), "config", "user.email", "issue8@example.invalid")
    (seed / "tracked.txt").write_text("initial synthetic content\n")
    run_git(home, "-C", str(seed), "add", "tracked.txt")
    run_git(home, "-C", str(seed), "commit", "-m", "synthetic base")
    run_git(home, "clone", "--bare", "--quiet", str(seed), str(bare))
    run_git(home, "clone", "--quiet", str(bare), str(clone))
    run_git(home, "-C", str(clone), "config", "user.name", "Issue 8 Fixture")
    run_git(home, "-C", str(clone), "config", "user.email", "issue8@example.invalid")
    first.parent.mkdir()
    run_git(home, "-C", str(clone), "worktree", "add", "-b", "implementation", str(first), "main")
    run_git(home, "-C", str(clone), "worktree", "add", "-b", "design", str(second), "main")
    (second / "design-only.txt").write_text("ISSUE8_SYNTHETIC_MARKER\n")
    run_git(home, "-C", str(second), "add", "design-only.txt")
    run_git(home, "-C", str(second), "commit", "-m", "synthetic design change")
    run_git(home, "-C", str(second), "push", str(bare), "design")
    run_git(home, "clone", "--quiet", str(bare), str(independent))

    common = Path(run_git(home, "-C", str(first), "rev-parse", "--git-common-dir").stdout.strip())
    if not common.is_absolute():
        common = (first / common).resolve()
    first_admin = Path(run_git(home, "-C", str(first), "rev-parse", "--absolute-git-dir").stdout.strip())
    return Fixture(root, home, seed, bare, clone, first, second, independent, common.resolve(), first_admin.resolve())


def metadata_path(fixture: Fixture, worktree: Path, name: str) -> Path:
    """Return an absolute Git metadata path for one linked worktree."""

    value = run_git(fixture.home, "-C", str(worktree), "rev-parse", "--git-path", name).stdout.strip()
    path = Path(value)
    return (path if path.is_absolute() else worktree / path).resolve()


def fixture_is_safe_to_remove(home: Path, clone: Path) -> bool:
    """Refuse test-fixture removal while a worktree is locked or dirty."""

    root = clone.parent
    if any(root.rglob("*.lock")):
        return False
    if not (clone / ".git").exists():
        return True
    listing = run_git(home, "-C", str(clone), "worktree", "list", "--porcelain", check=False)
    if listing.returncode:
        return False
    for block in listing.stdout.split("\n\n"):
        lines = block.splitlines()
        if "locked" in lines:
            return False
        path_line = next((line[5:] for line in lines if line.startswith("worktree ")), None)
        if path_line and Path(path_line).exists():
            status = run_git(home, "-C", path_line, "status", "--porcelain", check=False)
            if status.returncode or status.stdout:
                return False
    return True


def sandbox_call(
    fixture: Fixture,
    command: list[str],
    *,
    common_writable: bool = False,
    admin_writable: bool = False,
    worktree_writable: bool = False,
    extra_env: dict[str, str] | None = None,
    caller_env: dict[str, str] | None = None,
    worktree: Path | None = None,
) -> subprocess.CompletedProcess[str]:
    """Run a fixed local probe with only one worktree and selected metadata mounted."""

    if BWRAP is None or SANDBOX_GIT is None:
        raise RuntimeError("bubblewrap or sandbox Git unavailable; isolation not run")
    common_mode = "--bind" if common_writable else "--ro-bind"
    admin_mode = "--bind" if admin_writable else "--ro-bind"
    worktree_mode = "--bind" if worktree_writable else "--ro-bind"
    selected_tree = worktree or fixture.first
    selected_common_value = run_git(
        fixture.home, "-C", str(selected_tree), "rev-parse", "--git-common-dir"
    ).stdout.strip()
    selected_common = Path(selected_common_value)
    if not selected_common.is_absolute():
        selected_common = (selected_tree / selected_common).resolve()
    selected_admin = Path(
        run_git(fixture.home, "-C", str(selected_tree), "rev-parse", "--absolute-git-dir").stdout.strip()
    )
    target_dirs = {fixture.root, selected_tree, selected_common, selected_admin}
    for path in tuple(target_dirs):
        parent = path.parent
        while parent != fixture.root and fixture.root in parent.parents:
            target_dirs.add(parent)
            parent = parent.parent
    directory_args: list[str] = []
    for path in sorted(target_dirs, key=lambda item: (len(item.parts), str(item))):
        directory_args.extend(["--dir", str(path)])
    args = [
        BWRAP,
        "--unshare-user",
        "--unshare-pid",
        "--unshare-net",
        "--die-with-parent",
        "--ro-bind", "/usr", "/usr",
        "--ro-bind", "/lib", "/lib",
        "--ro-bind", "/lib64", "/lib64",
        "--symlink", "usr/bin", "/bin",
        "--proc", "/proc",
        "--dev", "/dev",
        "--tmpfs", "/tmp",
        "--tmpfs", "/home",
        "--dir", "/home/agent",
        *directory_args,
        common_mode, str(selected_common), str(selected_common),
    ]
    if selected_admin != selected_common:
        args.extend([admin_mode, str(selected_admin), str(selected_admin)])
    args.extend([
        worktree_mode, str(selected_tree), str(selected_tree),
        "--clearenv",
        "--setenv", "PATH", "/usr/bin:/bin",
        "--setenv", "HOME", "/home/agent",
        "--setenv", "GIT_CONFIG_NOSYSTEM", "1",
        "--setenv", "GIT_CONFIG_GLOBAL", "/dev/null",
        "--setenv", "GIT_ATTR_NOSYSTEM", "1",
        "--setenv", "GIT_TERMINAL_PROMPT", "0",
        "--setenv", "GIT_OPTIONAL_LOCKS", "0",
        "--setenv", "LC_ALL", "C",
    ])
    for key, value in (extra_env or {}).items():
        args.extend(["--setenv", key, value])
    sandbox_command = [SANDBOX_GIT, *command[1:]] if command and command[0] == GIT else command
    args.extend(["--chdir", str(selected_tree), "--", *sandbox_command])
    return subprocess.run(args, env=caller_env, text=True, capture_output=True, timeout=10)
