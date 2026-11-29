"""Regression tests for the human-operated outer isolation supervisor."""

import importlib.util
import pathlib
import sys
import unittest


sys.dont_write_bytecode = True
supervisor_path = pathlib.Path(__file__).with_name("ordior-verify-supervisor.py")
spec = importlib.util.spec_from_file_location("ordior_verify_supervisor", supervisor_path)
supervisor = importlib.util.module_from_spec(spec)
spec.loader.exec_module(supervisor)


class VersionMatchTest(unittest.TestCase):
    """Require exact pinned versions and the expected systemd major version."""

    def test_semver_requires_full_token(self):
        self.assertTrue(supervisor.version_matches("Claude Code 2.1.330", "2.1.330"))
        self.assertFalse(supervisor.version_matches("Claude Code 2.1.3300", "2.1.330"))
        self.assertFalse(supervisor.version_matches("Claude Code 2.1.330-beta", "2.1.330"))
        self.assertFalse(supervisor.version_matches("Node.js v24.22.30", "v24.22.3"))

    def test_systemd_requires_expected_major(self):
        self.assertTrue(supervisor.version_matches("systemd 255 (255.4)", "systemd 255"))
        self.assertFalse(supervisor.version_matches("systemd 2550", "systemd 255"))


if __name__ == "__main__":
    unittest.main()
