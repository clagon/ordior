"""Local-only Git worktree and bubblewrap fixtures for Issue #8."""

from __future__ import annotations

import os
import shutil
import stat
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
    run_git(home, "clone", "--bare", "--no-hardlinks", "--quiet", str(seed), str(bare))
    run_git(home, "clone", "--no-hardlinks", "--quiet", str(bare), str(clone))
    run_git(home, "-C", str(clone), "config", "user.name", "Issue 8 Fixture")
    run_git(home, "-C", str(clone), "config", "user.email", "issue8@example.invalid")
    first.parent.mkdir()
    run_git(home, "-C", str(clone), "worktree", "add", "-b", "implementation", str(first), "main")
    run_git(home, "-C", str(clone), "worktree", "add", "-b", "design", str(second), "main")
    (second / "design-only.txt").write_text("ISSUE8_SYNTHETIC_MARKER\n")
    run_git(home, "-C", str(second), "add", "design-only.txt")
    run_git(home, "-C", str(second), "commit", "-m", "synthetic design change")
    run_git(home, "-C", str(second), "push", str(bare), "design")
    run_git(home, "clone", "--no-hardlinks", "--quiet", str(bare), str(independent))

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


def _repository_git_dir(worktree: Path, root: Path) -> Path | None:
    """Resolve a fixture repository's Git metadata only after lexical containment checks."""

    marker = worktree / ".git"
    try:
        marker_mode = marker.lstat().st_mode
    except OSError:
        return None
    if stat.S_ISLNK(marker_mode):
        return None
    if stat.S_ISDIR(marker_mode):
        git_dir = marker
    elif stat.S_ISREG(marker_mode):
        lines = marker.read_text().splitlines()
        if len(lines) != 1 or not lines[0].startswith("gitdir: "):
            return None
        git_dir = Path(lines[0][len("gitdir: "):])
        if not git_dir.is_absolute():
            git_dir = worktree / git_dir
    else:
        return None

    lexical_git_dir = Path(os.path.abspath(git_dir))
    if lexical_git_dir != root and root not in lexical_git_dir.parents:
        return None
    resolved_git_dir = lexical_git_dir.resolve(strict=True)
    if resolved_git_dir != root and root not in resolved_git_dir.parents:
        return None

    common_dir_file = resolved_git_dir / "commondir"
    try:
        common_mode = common_dir_file.lstat().st_mode
    except FileNotFoundError:
        common_mode = None
    if common_mode is not None:
        if not stat.S_ISREG(common_mode):
            return None
        common_value = common_dir_file.read_text().strip()
        common_dir = Path(common_value)
        if not common_dir.is_absolute():
            common_dir = resolved_git_dir / common_dir
        lexical_common_dir = Path(os.path.abspath(common_dir))
        if lexical_common_dir != root and root not in lexical_common_dir.parents:
            return None
        resolved_common_dir = lexical_common_dir.resolve(strict=True)
        if resolved_common_dir != root and root not in resolved_common_dir.parents:
            return None
    return resolved_git_dir


def fixture_is_safe_to_remove(root: Path) -> bool:
    """Remove only a complete, clean fixture whose state stays under its temp root."""

    temp_root = Path("/tmp")
    if root.parent != temp_root or not root.name.startswith("ordior-issue8-") or root.is_symlink():
        return False
    try:
        resolved_root = root.resolve(strict=True)
        if resolved_root.parent != temp_root.resolve(strict=True) or not resolved_root.is_dir():
            return False

        required_entries = {"home", "seed", "origin.git", "clone", "worktrees", "independent-clone"}
        if not required_entries.issubset({entry.name for entry in resolved_root.iterdir()}):
            return False

        for current, directories, files in os.walk(resolved_root, followlinks=False):
            current_path = Path(current)
            if current_path.is_symlink():
                return False
            if any((current_path / name).is_symlink() for name in directories + files):
                return False
            if any(name.endswith(".lock") for name in files):
                return False

        home = resolved_root / "home"
        if any(home.iterdir()):
            return False
        repositories = [resolved_root / "seed", resolved_root / "clone", resolved_root / "independent-clone"]
        for repository in repositories:
            if _repository_git_dir(repository, resolved_root) is None:
                return False
            top = run_git(home, "-C", str(repository), "rev-parse", "--show-toplevel", check=False)
            if top.returncode or Path(top.stdout.strip()).resolve(strict=True) != repository:
                return False
            status = run_git(
                home, "-C", str(repository), "status", "--porcelain", "--untracked-files=all", check=False
            )
            if status.returncode or status.stdout:
                return False

        bare_check = run_git(
            home, "--git-dir", str(resolved_root / "origin.git"), "rev-parse", "--is-bare-repository", check=False
        )
        if bare_check.returncode or bare_check.stdout.strip() != "true":
            return False

        listing = run_git(
            home, "-C", str(resolved_root / "clone"), "worktree", "list", "--porcelain", check=False
        )
        if listing.returncode:
            return False

        listed_worktrees: set[Path] = set()
        for block in listing.stdout.strip().split("\n\n"):
            lines = block.splitlines()
            if any(line == "locked" or line.startswith("locked ") for line in lines):
                return False
            path_line = next((line[len("worktree "):] for line in lines if line.startswith("worktree ")), None)
            if path_line is None:
                return False
            worktree = Path(path_line)
            if not worktree.is_absolute():
                return False
            lexical_worktree = Path(os.path.abspath(worktree))
            if lexical_worktree != resolved_root and resolved_root not in lexical_worktree.parents:
                return False
            resolved_worktree = lexical_worktree.resolve(strict=True)
            if resolved_worktree != resolved_root and resolved_root not in resolved_worktree.parents:
                return False
            if not resolved_worktree.is_dir():
                return False
            if _repository_git_dir(resolved_worktree, resolved_root) is None:
                return False
            status = run_git(
                home, "-C", str(resolved_worktree), "status", "--porcelain", "--untracked-files=all", check=False
            )
            if status.returncode or status.stdout:
                return False
            listed_worktrees.add(resolved_worktree)

        worktree_root = resolved_root / "worktrees"
        actual_worktrees = {path.resolve(strict=True) for path in worktree_root.iterdir()}
        listed_linked_worktrees = {path for path in listed_worktrees if path != resolved_root / "clone"}
        listed_worktree_children = {path for path in listed_linked_worktrees if path.parent == worktree_root}
        if actual_worktrees != listed_worktree_children:
            return False
        expected_entries = required_entries | {
            path.name for path in listed_linked_worktrees if path.parent == resolved_root
        }
        if {entry.name for entry in resolved_root.iterdir()} != expected_entries:
            return False
        return resolved_root / "clone" in listed_worktrees
    except (OSError, RuntimeError, subprocess.SubprocessError):
        return False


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
