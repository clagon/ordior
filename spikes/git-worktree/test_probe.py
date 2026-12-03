import os
import shutil
import sys
import subprocess
import stat
import tempfile
import time
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest.mock import patch

import probe


class GitWorktreeIsolationTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="ordior-issue8-", dir="/tmp"))
        self.fixture = None
        self.addCleanup(self.cleanup_fixture)
        self.fixture = probe.prepare_fixture(self.root)

    def cleanup_fixture(self):
        if not (self.root.exists() or self.root.is_symlink()):
            print("fixture_cleanup=already_absent", file=sys.stderr)
        elif probe.fixture_is_safe_to_remove(self.root):
            try:
                shutil.rmtree(self.root)
            except OSError:
                print(f"fixture_cleanup=incomplete path={self.root}", file=sys.stderr)
            else:
                if self.root.exists() or self.root.is_symlink():
                    print(f"fixture_cleanup=incomplete path={self.root}", file=sys.stderr)
                else:
                    print("fixture_cleanup=removed", file=sys.stderr)
        else:
            print(f"fixture_cleanup=retained path={self.root}", file=sys.stderr)

    def test_worktrees_share_repository_metadata_but_not_worktree_state(self):
        fixture = self.fixture
        common_a = Path(probe.run_git(fixture.home, "-C", str(fixture.first), "rev-parse", "--git-common-dir").stdout.strip()).resolve()
        common_b = Path(probe.run_git(fixture.home, "-C", str(fixture.second), "rev-parse", "--git-common-dir").stdout.strip()).resolve()
        admin_b = Path(probe.run_git(fixture.home, "-C", str(fixture.second), "rev-parse", "--absolute-git-dir").stdout.strip()).resolve()
        self.assertEqual(common_a, common_b)
        self.assertNotEqual(fixture.first_admin, admin_b)
        for name in ("config", "objects", "refs", "hooks"):
            self.assertEqual(probe.metadata_path(fixture, fixture.first, name), probe.metadata_path(fixture, fixture.second, name))
        self.assertNotEqual(probe.metadata_path(fixture, fixture.first, "HEAD"), probe.metadata_path(fixture, fixture.second, "HEAD"))
        self.assertNotEqual(fixture.first / "design-only.txt", fixture.second / "design-only.txt")
        self.assertEqual(
            probe.run_git(fixture.home, "-C", str(fixture.first), "show", "design:design-only.txt").stdout,
            "ISSUE8_SYNTHETIC_MARKER\n",
        )

    def test_bubblewrap_hides_other_worktree_but_exposes_shared_objects(self):
        fixture = self.fixture
        script = """set -eu
git status --porcelain >/dev/null
if test "${ISSUE8_CALLER_SENTINEL+x}" = x; then exit 30; fi
if test -e "$1"; then exit 31; fi
git show design:design-only.txt | grep -Fx ISSUE8_SYNTHETIC_MARKER >/dev/null
: > /tmp/issue8-validation-output
if /usr/bin/touch "$2/review-write" 2>/dev/null; then exit 32; fi
printf 'status=passed direct=hidden metadata=visible temp_write=allowed review_write=denied netns='
readlink /proc/self/ns/net
"""
        result = probe.sandbox_call(
            fixture,
            ["/usr/bin/dash", "-c", script, "issue8", str(fixture.second), str(fixture.first)],
            caller_env={"PATH": "/usr/bin:/bin", "ISSUE8_CALLER_SENTINEL": "host-only"},
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("status=passed direct=hidden metadata=visible temp_write=allowed review_write=denied", result.stdout)
        self.assertNotEqual(result.stdout.split("netns=")[-1].strip(), os.readlink("/proc/self/ns/net"))
        attempted_path = fixture.first / "review-write"
        self.assertFalse(attempted_path.exists() or attempted_path.is_symlink())

    def test_independent_clone_has_separate_metadata_but_only_its_fetched_objects(self):
        fixture = self.fixture
        independent_common = Path(
            probe.run_git(fixture.home, "-C", str(fixture.independent), "rev-parse", "--git-common-dir").stdout.strip()
        ).resolve()
        self.assertNotEqual(independent_common, fixture.common)
        self.assertNotEqual(
            probe.metadata_path(fixture, fixture.independent, "objects"),
            probe.metadata_path(fixture, fixture.first, "objects"),
        )
        independent_inodes = self.object_inodes(probe.metadata_path(fixture, fixture.independent, "objects"))
        source_object_dirs = [
            fixture.seed / ".git" / "objects",
            fixture.bare / "objects",
            probe.metadata_path(fixture, fixture.first, "objects"),
        ]
        self.assertTrue(independent_inodes)
        for object_dir in source_object_dirs:
            self.assertFalse(independent_inodes & self.object_inodes(object_dir), object_dir)
        self.assertEqual(
            probe.run_git(fixture.home, "-C", str(fixture.independent), "show", "origin/design:design-only.txt").stdout,
            "ISSUE8_SYNTHETIC_MARKER\n",
        )
        script = """set -eu
if test -e "$1"; then exit 41; fi
git show origin/design:design-only.txt | grep -Fx ISSUE8_SYNTHETIC_MARKER >/dev/null
printf 'independent_metadata=separate fetched_object=visible other_worktree=hidden\\n'
"""
        result = probe.sandbox_call(
            fixture,
            ["/usr/bin/dash", "-c", script, "issue8", str(fixture.second)],
            worktree=fixture.independent,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("independent_metadata=separate fetched_object=visible other_worktree=hidden", result.stdout)

    @staticmethod
    def object_inodes(objects: Path) -> set[tuple[int, int]]:
        inodes = set()
        for current, _, files in os.walk(objects, followlinks=False):
            for name in files:
                path = Path(current) / name
                metadata = path.lstat()
                if stat.S_ISREG(metadata.st_mode):
                    inodes.add((metadata.st_dev, metadata.st_ino))
        return inodes

    def test_cleanup_refuses_a_reasoned_worktree_lock_without_other_dirty_state(self):
        fixture = self.fixture
        locked = probe.run_git(
            fixture.home, "-C", str(fixture.clone), "worktree", "lock", "--reason", "synthetic test", str(fixture.second)
        )
        self.assertEqual(locked.returncode, 0)
        self.addCleanup(
            probe.run_git, fixture.home, "-C", str(fixture.clone), "worktree", "unlock", str(fixture.second)
        )
        listing = probe.run_git(
            fixture.home, "-C", str(fixture.clone), "worktree", "list", "--porcelain"
        ).stdout
        self.assertIn("locked synthetic test", listing)
        self.assertEqual(listing.count("locked "), 1)
        for repository in (fixture.seed, fixture.clone, fixture.independent, fixture.first, fixture.second):
            self.assertEqual(
                probe.run_git(fixture.home, "-C", str(repository), "status", "--porcelain", "--untracked-files=all").stdout,
                "",
            )
        self.assertFalse(any(fixture.root.rglob("*.lock")))
        self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))

    def test_cleanup_refuses_a_lock_without_a_reason(self):
        fixture = self.fixture
        self.assertEqual(
            probe.run_git(fixture.home, "-C", str(fixture.clone), "worktree", "lock", str(fixture.second)).returncode,
            0,
        )
        self.addCleanup(
            probe.run_git, fixture.home, "-C", str(fixture.clone), "worktree", "unlock", str(fixture.second)
        )
        listing = probe.run_git(
            fixture.home, "-C", str(fixture.clone), "worktree", "list", "--porcelain"
        ).stdout
        self.assertIn("\nlocked\n", listing)
        self.assertFalse(any(fixture.root.rglob("*.lock")))
        self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))

    def test_cleanup_checks_independent_clone_partial_setup_and_query_errors(self):
        fixture = self.fixture
        dirty_file = fixture.independent / "uncommitted-synthetic.txt"
        dirty_file.write_text("synthetic dirty state\n")
        self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))
        dirty_file.unlink()

        real_run_git = probe.run_git

        def fail_independent_status(home, *args, **kwargs):
            if str(fixture.independent) in args and "status" in args:
                return subprocess.CompletedProcess(args, 128, "", "synthetic status failure")
            return real_run_git(home, *args, **kwargs)

        with patch.object(probe, "run_git", side_effect=fail_independent_status):
            self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))

        partial_root = Path(tempfile.mkdtemp(prefix="ordior-issue8-partial-", dir="/tmp"))
        (partial_root / "home").mkdir()
        (partial_root / "seed").mkdir()
        self.assertFalse(probe.fixture_is_safe_to_remove(partial_root))
        shutil.rmtree(partial_root)

    def test_cleanup_rejects_metadata_that_points_outside_fixture(self):
        fixture = self.fixture
        git_file = fixture.second / ".git"
        original = git_file.read_bytes()
        self.addCleanup(git_file.write_bytes, original)
        git_file.write_text("gitdir: /tmp/ordior-issue8-outside-must-not-be-read\n")
        self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))
        self.assertTrue(fixture.root.is_dir())

    def test_read_only_metadata_blocks_staging_but_writable_metadata_runs_shared_hook(self):
        fixture = self.fixture
        (fixture.first / "tracked.txt").write_text("changed synthetic content\n")
        readonly = probe.sandbox_call(
            fixture,
            [probe.GIT, "-C", str(fixture.first), "add", "--", "tracked.txt"],
            admin_writable=True,
            worktree_writable=True,
        )
        self.assertNotEqual(readonly.returncode, 0)
        self.assertIn("read-only file system", readonly.stderr.lower())

        hooks = probe.metadata_path(fixture, fixture.first, "hooks")
        hooks.mkdir(exist_ok=True)
        hook = hooks / "pre-commit"
        hook.write_text(
            "#!/bin/sh\n"
            "common=$(git rev-parse --git-common-dir) || exit 71\n"
            "printf 'HOOK_RAN\\n' > \"$common/issue8-hook-marker\" || exit 72\n"
            "if /usr/bin/touch \"$ISSUE8_OTHER_WORKTREE/should-not-exist\" 2>/dev/null; then exit 73; fi\n"
        )
        hook.chmod(0o755)
        env = {"ISSUE8_OTHER_WORKTREE": str(fixture.second)}
        staged = probe.sandbox_call(
            fixture,
            [probe.GIT, "-C", str(fixture.first), "add", "--", "tracked.txt"],
            common_writable=True,
            admin_writable=True,
            worktree_writable=True,
            extra_env=env,
        )
        self.assertEqual(staged.returncode, 0, staged.stderr)
        committed = probe.sandbox_call(
            fixture,
            [probe.GIT, "-C", str(fixture.first), "commit", "-m", "synthetic isolated change"],
            common_writable=True,
            admin_writable=True,
            worktree_writable=True,
            extra_env=env,
        )
        self.assertEqual(committed.returncode, 0, committed.stderr)
        self.assertEqual((fixture.common / "issue8-hook-marker").read_text(), "HOOK_RAN\n")
        self.assertFalse((fixture.second / "should-not-exist").exists())

    def test_concurrent_branch_claim_lock_and_dirty_removal_fail_safely(self):
        fixture = self.fixture
        barrier = threading.Barrier(2)
        paths = [fixture.root / "worktrees" / "race-a", fixture.root / "worktrees" / "race-b"]

        def add_racing_worktree(path):
            barrier.wait(timeout=3)
            return probe.run_git(
                fixture.home,
                "-C", str(fixture.clone), "worktree", "add", "-b", "same-branch", str(path), "main",
                check=False,
            )

        with ThreadPoolExecutor(max_workers=2) as pool:
            results = list(pool.map(add_racing_worktree, paths))
        self.assertEqual(sum(result.returncode == 0 for result in results), 1)
        listing = probe.run_git(fixture.home, "-C", str(fixture.clone), "worktree", "list", "--porcelain").stdout
        self.assertEqual(listing.count("branch refs/heads/same-branch"), 1)

        probe.run_git(fixture.home, "-C", str(fixture.clone), "worktree", "lock", "--reason", "synthetic Issue 8 test", str(fixture.second))
        locked_remove = probe.run_git(fixture.home, "-C", str(fixture.clone), "worktree", "remove", str(fixture.second), check=False)
        self.assertNotEqual(locked_remove.returncode, 0)
        self.assertTrue(fixture.second.is_dir())

        changed = fixture.first / "tracked.txt"
        changed.write_text("uncommitted synthetic change\n")
        index_lock = fixture.first_admin / "index.lock"
        holder = subprocess.Popen(
            [sys.executable, "-c", "import pathlib,sys,time; pathlib.Path(sys.argv[1]).write_text('synthetic active lock'); time.sleep(30)", str(index_lock)],
            env=probe.git_env(fixture.home),
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        try:
            for _ in range(100):
                if index_lock.exists():
                    break
                time.sleep(0.01)
            self.assertTrue(index_lock.exists())
            blocked_add = probe.run_git(fixture.home, "-C", str(fixture.first), "add", "--", "tracked.txt", check=False)
            self.assertNotEqual(blocked_add.returncode, 0)
            self.assertTrue(index_lock.exists())
            self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))
        finally:
            if holder.poll() is None:
                holder.terminate()
            holder.wait(timeout=3)
        self.assertTrue(index_lock.exists())
        self.assertFalse(probe.fixture_is_safe_to_remove(fixture.root))
        # The test owns this synthetic lock and removes it only after its holder exits.
        index_lock.unlink()

        interrupted_code = (
            "import subprocess,sys; args=sys.argv[1:-2]; home=sys.argv[-2]; path=sys.argv[-1]; "
            "env={'PATH':path,'HOME':home,'GIT_CONFIG_NOSYSTEM':'1',"
            "'GIT_CONFIG_GLOBAL':'/dev/null','GIT_TERMINAL_PROMPT':'0','LC_ALL':'C'}; "
            "r=subprocess.run(args, env=env); "
            "raise SystemExit(75 if r.returncode == 0 else r.returncode)"
        )
        interrupted = subprocess.run(
            [
                sys.executable, "-c", interrupted_code,
                probe.GIT, "-C", str(fixture.first), "add", "--", "tracked.txt",
                fixture.home.as_posix(), probe.git_env(fixture.home)["PATH"],
            ],
            env=probe.git_env(fixture.home),
            text=True,
            capture_output=True,
        )
        self.assertEqual(interrupted.returncode, 75)
        resumed_status = probe.run_git(fixture.home, "-C", str(fixture.first), "status", "--porcelain").stdout
        self.assertIn("tracked.txt", resumed_status)
        self.assertIn("uncommitted synthetic change", probe.run_git(fixture.home, "-C", str(fixture.first), "diff", "--cached", "--", "tracked.txt").stdout)
        dirty_remove = probe.run_git(fixture.home, "-C", str(fixture.clone), "worktree", "remove", str(fixture.first), check=False)
        self.assertNotEqual(dirty_remove.returncode, 0)
        self.assertEqual(changed.read_text(), "uncommitted synthetic change\n")
        self.assertIn("tracked.txt", probe.run_git(fixture.home, "-C", str(fixture.first), "status", "--short").stdout)

        # These explicit operations clean only this test's disposable fixture.
        probe.run_git(fixture.home, "-C", str(fixture.first), "restore", "--source=HEAD", "--staged", "--worktree", "--", "tracked.txt")
        probe.run_git(fixture.home, "-C", str(fixture.clone), "worktree", "unlock", str(fixture.second))


if __name__ == "__main__":
    unittest.main()
