"""Regression tests for the human-operated outer isolation supervisor."""

import importlib.util
import io
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import time
import unittest
from contextlib import ExitStack, redirect_stderr, redirect_stdout
from unittest import mock


sys.dont_write_bytecode = True
supervisor_path = pathlib.Path(__file__).with_name("ordior-verify-supervisor.py")
spec = importlib.util.spec_from_file_location("ordior_verify_supervisor", supervisor_path)
supervisor = importlib.util.module_from_spec(spec)
spec.loader.exec_module(supervisor)


class StartupDiagnosticClassificationTest(unittest.TestCase):
    """Keep CLI startup error classes bounded and distinguishable."""

    def test_json_status_contains_start_and_exit_records(self):
        output = (
            '{"child-pid":17,"mnt-namespace":101,"net-namespace":102,'
            '"pid-namespace":103}\n'
            '{"exit-code":0}\n'
        )
        child_started, exit_code, malformed = supervisor.parse_bwrap_json_status(output)
        self.assertTrue(child_started)
        self.assertEqual(exit_code, 0)
        self.assertFalse(malformed)

    def test_json_status_ignores_unknown_members_and_objects(self):
        output = (
            '{"future-status":"before"}\n'
            '{"child-pid":17,"mnt-namespace":101,"future-member":true}\n'
            '{"exit-code":0,"future-member":"after"}\n'
            '{"future-status":"after"}\n'
        )
        self.assertEqual(
            supervisor.parse_bwrap_json_status(output),
            (True, 0, False),
        )

    def test_json_status_rejects_missing_malformed_duplicate_and_out_of_order_records(self):
        cases = (
            ("", False, None, False),
            ('{"child-pid":17}\n', True, None, False),
            ('{"child-pid":17}\nnot-json\n', True, None, True),
            ('{"child-pid":17}\n{"exit-code":0}\n{"exit-code":0}\n', True, 0, True),
            ('{"child-pid":17}\n{"child-pid":18}\n', True, None, True),
            ('{"exit-code":0}\n{"child-pid":17}\n', False, None, True),
            ('{"child-pid":true}\n{"exit-code":0}\n', False, None, True),
            ('{"child-pid":0}\n{"exit-code":0}\n', False, None, True),
            ('{"child-pid":17,"exit-code":0}\n', False, None, True),
            ('{"child-pid":17,"child-pid":18}\n', False, None, True),
            ('{"child-pid":17}\n{"exit-code":true}\n', True, None, True),
            ('{"child-pid":17}\n{"exit-code":256}\n', True, None, True),
            ('{"child-pid":17}\n[]\n', True, None, True),
        )
        for output, expected_started, expected_exit, expected_malformed in cases:
            with self.subTest(output=output):
                child_started, exit_code, malformed = supervisor.parse_bwrap_json_status(output)
                self.assertEqual(child_started, expected_started)
                self.assertEqual(exit_code, expected_exit)
                self.assertEqual(malformed, expected_malformed)

    def test_json_status_fd_is_inserted_before_bwrap_separator_after_wrappers(self):
        prefix = [
            "/usr/sbin/runuser", "-u", "agent", "--",
            "/usr/bin/setpriv", "--no-new-privs", "/usr/bin/bwrap",
            "--ro-bind", "/usr", "/usr", "--",
        ]
        self.assertEqual(
            supervisor.with_bwrap_json_status(prefix, 17),
            [
                "/usr/sbin/runuser", "-u", "agent", "--",
                "/usr/bin/setpriv", "--no-new-privs", "/usr/bin/bwrap",
                "--ro-bind", "/usr", "/usr", "--json-status-fd", "17", "--",
            ],
        )

    def test_status_fd_close_in_child_preserves_captured_stdout_and_stderr(self):
        with tempfile.TemporaryDirectory() as temporary:
            executable = pathlib.Path(temporary) / "fake-bwrap.py"
            executable.write_text(
                "import os, sys\n"
                "fd = int(sys.argv[1])\n"
                "os.write(fd, b'{\\\"child-pid\\\":17}\\n')\n"
                "pid = os.fork()\n"
                "if pid == 0:\n"
                "    os.close(fd)\n"
                "    os.write(1, b'CLI_STDOUT_SENTINEL\\n')\n"
                "    os.write(2, b'CLI_STDERR_SENTINEL\\n')\n"
                "    os._exit(0)\n"
                "_, status = os.waitpid(pid, 0)\n"
                "os.write(fd, b'{\\\"exit-code\\\":%d}\\n' % os.waitstatus_to_exitcode(status))\n"
                "sys.exit(os.waitstatus_to_exitcode(status))\n",
                encoding="ascii",
            )
            status_fd = os.memfd_create("ordior-test-status", os.MFD_CLOEXEC)
            try:
                result = supervisor.run(
                    [sys.executable, str(executable), str(status_fd)],
                    capture=True,
                    pass_fds=(status_fd,),
                    timeout=5,
                )
                status_output = os.pread(status_fd, 4096, 0).decode("utf-8")
            finally:
                os.close(status_fd)

        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "CLI_STDOUT_SENTINEL\n")
        self.assertEqual(result.stderr, "CLI_STDERR_SENTINEL\n")
        self.assertEqual(
            supervisor.parse_bwrap_json_status(status_output),
            (True, 0, False),
        )

    def test_version_check_rejects_missing_or_malformed_status_and_closes_fd(self):
        netns = pathlib.Path("/run/netns")
        prefix = ["/usr/bin/runuser", "-u", "agent", "--", "/usr/bin/setpriv", "--no-new-privs",
                  "/usr/bin/bwrap", "--"]
        cases = (
            "",
            "not-json\n",
            '{"child-pid":17}\n',
            '{"child-pid":17}\n{"exit-code":0}\nextra\n',
        )
        for status_output in cases:
            status_fds = []

            def run_with_status(*_args, pass_fds=(), **_kwargs):
                status_fds.extend(pass_fds)
                if status_output:
                    os.write(pass_fds[0], status_output.encode("ascii"))
                return subprocess.CompletedProcess(
                    args=["fixed"], returncode=0, stdout="2.1.330 (Claude Code)\n", stderr=""
                )

            with self.subTest(status_output=status_output), mock.patch.object(
                supervisor, "run_in_netns", side_effect=run_with_status
            ):
                with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                    supervisor.verify_cli_version(netns, prefix, "/fixed/claude", "2.1.330")
                self.assertIn(caught.exception.error_class, {"unknown"})
            self.assertEqual(len(status_fds), 1)
            with self.assertRaises(OSError):
                os.fstat(status_fds[0])

    def test_version_check_timeout_kills_child_and_closes_status_fd(self):
        netns = pathlib.Path("/run/netns")
        prefix = ["/usr/bin/runuser", "-u", "agent", "--", "/usr/bin/setpriv", "--no-new-privs",
                  "/usr/bin/bwrap", "--"]
        child_pids = []
        status_fds = []

        def run_until_timeout(*_args, pass_fds=(), **_kwargs):
            self.assertTrue(_kwargs.get("kill_process_group"))
            status_fds.extend(pass_fds)
            try:
                return supervisor.run(
                    [
                        sys.executable,
                        "-c",
                        "import os,subprocess,sys,time; child=subprocess.Popen([sys.executable,'-c','import time; time.sleep(10)']); print(os.getpid(),child.pid,flush=True); time.sleep(10)",
                    ],
                    capture=True,
                    timeout=0.1,
                    pass_fds=pass_fds,
                    kill_process_group=True,
                )
            except subprocess.TimeoutExpired as exc:
                output = exc.stdout or b""
                if isinstance(output, str):
                    output = output.encode("utf-8")
                child_pids.extend(int(pid) for pid in output.splitlines()[0].split())
                raise

        with mock.patch.object(supervisor, "run_in_netns", side_effect=run_until_timeout):
            with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                supervisor.verify_cli_version(netns, prefix, "/fixed/claude", "2.1.330")
        self.assertEqual(caught.exception.error_class, "timeout")
        self.assertEqual(len(status_fds), 1)
        with self.assertRaises(OSError):
            os.fstat(status_fds[0])
        self.assertEqual(len(child_pids), 2)
        for pid in child_pids:
            deadline = time.monotonic() + 1
            while time.monotonic() < deadline:
                stat_path = pathlib.Path(f"/proc/{pid}/stat")
                if not stat_path.exists():
                    break
                state = stat_path.read_text().rsplit(")", 1)[1].split()[0]
                if state == "Z":
                    break
                time.sleep(0.01)
            else:
                self.fail("timed-out command process group still has a live process")

    def test_version_check_rejects_exit_code_mismatch_and_closes_status_fd(self):
        netns = pathlib.Path("/run/netns")
        prefix = ["/usr/bin/runuser", "-u", "agent", "--", "/usr/bin/setpriv", "--no-new-privs",
                  "/usr/bin/bwrap", "--"]
        status_fds = []

        def run_with_mismatched_exit(*_args, pass_fds=(), **kwargs):
            self.assertTrue(kwargs.get("kill_process_group"))
            status_fds.extend(pass_fds)
            os.write(pass_fds[0], b'{"child-pid":17}\n{"exit-code":0}\n')
            return subprocess.CompletedProcess(
                args=["fixed"], returncode=1, stdout="2.1.330 (Claude Code)\n", stderr=""
            )

        with mock.patch.object(supervisor, "run_in_netns", side_effect=run_with_mismatched_exit):
            with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                supervisor.verify_cli_version(netns, prefix, "/fixed/claude", "2.1.330")
        self.assertEqual(caught.exception.error_class, "unknown")
        self.assertEqual(len(status_fds), 1)
        with self.assertRaises(OSError):
            os.fstat(status_fds[0])

    def test_cli_launcher_attempts_only_the_fixed_version_command(self):
        self.assertIn("os.execv(sys.argv[1], sys.argv[1:])", supervisor.CLI_EXEC_LAUNCHER)
        self.assertIn(supervisor.CLI_EXEC_FAILURE_MARKER, supervisor.CLI_EXEC_LAUNCHER)
        self.assertEqual(supervisor.CLI_EXEC_LAUNCHER.count("os.execv("), 1)

    def test_cli_launcher_executes_a_fake_program_and_reports_exec_failure(self):
        with tempfile.TemporaryDirectory() as temporary:
            executable = pathlib.Path(temporary) / "fake-claude"
            executable.write_text("#!/bin/sh\nprintf '2.1.330 (Claude Code)\\n'\n", encoding="ascii")
            executable.chmod(0o555)
            success = subprocess.run(
                [sys.executable, "-c", supervisor.CLI_EXEC_LAUNCHER, str(executable), "--version"],
                capture_output=True,
                text=True,
                timeout=5,
                check=False,
            )
            failure = subprocess.run(
                [sys.executable, "-c", supervisor.CLI_EXEC_LAUNCHER, str(executable) + ".missing", "--version"],
                capture_output=True,
                text=True,
                timeout=5,
                check=False,
            )

        self.assertEqual(success.returncode, 0)
        self.assertEqual(success.stdout, "2.1.330 (Claude Code)\n")
        self.assertEqual(success.stderr, "")
        self.assertEqual(failure.returncode, 125)
        self.assertEqual(failure.stderr, supervisor.CLI_EXEC_FAILURE_MARKER + "\n")

    def test_offline_resolver_uses_only_empty_hosts_and_files(self):
        with tempfile.TemporaryDirectory() as temporary:
            config = pathlib.Path(temporary) / "config"
            config.mkdir()
            with (
                mock.patch.object(supervisor, "MOUNTED_PATHS", []),
                mock.patch.object(supervisor.os, "chown") as chown,
                mock.patch.object(supervisor, "run") as run,
            ):
                supervisor.prepare_offline_resolver(pathlib.Path(temporary))
                self.assertEqual((config / "hosts").read_text(), "")
                self.assertEqual((config / "resolv.conf").read_text(), "")
                self.assertEqual(
                    (config / "nsswitch.conf").read_text(),
                    "hosts: files\npasswd: files\ngroup: files\n",
                )
                self.assertEqual(
                    supervisor.MOUNTED_PATHS,
                    ["/etc/resolv.conf", "/etc/nsswitch.conf"],
                )
            self.assertEqual(chown.call_count, 3)
            self.assertEqual(run.call_count, 2)
            self.assertTrue(all("dns" not in str(call) for call in run.call_args_list))

    def test_cli_startup_test_calls_only_shared_startup_diagnostics(self):
        args = mock.Mock()
        runtime = pathlib.Path("/run/fixed-runtime")
        netns = pathlib.Path("/run/fixed-netns")
        with (
            mock.patch.object(supervisor, "startup_diagnostics") as diagnostics,
            mock.patch.object(supervisor, "run_in_netns") as command,
            mock.patch.object(supervisor, "logout") as logout,
            redirect_stdout(io.StringIO()),
        ):
            supervisor.run_cli_startup_tests(args, runtime, netns)
        diagnostics.assert_called_once_with(args, runtime, netns)
        command.assert_not_called()
        logout.assert_not_called()

    def test_deny_all_firewall_installs_ipv4_ipv6_input_forward_and_output_drops(self):
        state = supervisor.NetworkNamespaceState()
        with mock.patch.object(supervisor, "run_nft") as run_nft:
            supervisor.install_deny_all_firewall(state, pathlib.Path("/run/netns"))

        self.assertTrue(state.firewall_installed)
        self.assertEqual(run_nft.call_count, 2)
        rules = run_nft.call_args_list[0].kwargs["input_text"]
        for hook in ("input", "forward", "output"):
            self.assertIn(f"chain {hook}", rules)
            self.assertIn(f"hook {hook} priority 0; policy drop", rules)
        self.assertNotIn("accept", rules)
        self.assertNotIn("dport 53", rules)

    def test_deny_all_firewall_verifier_rejects_an_accept_rule(self):
        state = supervisor.NetworkNamespaceState()
        state.separated = True
        state.identity = "net:[123]"
        state.shared_identity = "net:[456]"
        chains = [
            {"chain": {"table": "ordior_egress", "name": name, "type": "filter", "hook": name,
                       "policy": "drop"}}
            for name in ("input", "forward", "output")
        ]
        rules = [
            {"rule": {"table": "ordior_egress", "chain": name,
                      "expr": [{"counter": {}}, {"drop": None}]}}
            for name in ("input", "forward", "output")
        ]
        result = mock.Mock(returncode=0, stdout=json.dumps({"nftables": chains + rules}), stderr="")
        with mock.patch.object(supervisor, "run_nft", return_value=result):
            supervisor.verify_deny_all_firewall(state, pathlib.Path("/run/netns"))

        rules[1]["rule"]["expr"] = [{"accept": None}]
        result.stdout = json.dumps({"nftables": chains + rules})
        with mock.patch.object(supervisor, "run_nft", return_value=result):
            with self.assertRaises(supervisor.SetupError):
                supervisor.verify_deny_all_firewall(state, pathlib.Path("/run/netns"))

    def test_offline_network_requires_only_loopback_and_no_non_loopback_routes(self):
        state = supervisor.NetworkNamespaceState()
        netns = pathlib.Path("/run/netns")
        outputs = (
            "1: lo: <LOOPBACK,UP> mtu 65536\n",
            "local 127.0.0.0/8 dev lo scope host src 127.0.0.1\n",
            "local ::1 dev lo proto kernel metric 0\n",
        )
        with (
            mock.patch.object(
                supervisor,
                "run_in_netns",
                side_effect=[mock.Mock(stdout=output) for output in outputs],
            ),
            mock.patch.object(supervisor, "verify_deny_all_firewall") as verify_firewall,
        ):
            supervisor.verify_offline_network(state, netns)
        verify_firewall.assert_called_once_with(state, netns)

        with (
            mock.patch.object(
                supervisor,
                "run_in_netns",
                side_effect=[
                    mock.Mock(stdout="1: lo: <LOOPBACK,UP> mtu 65536\n"),
                    mock.Mock(stdout="127.0.0.0/8 dev lo scope link\n"),
                    mock.Mock(stdout="default via 2001:db8::1 dev eth0\n"),
                ],
            ),
            mock.patch.object(supervisor, "verify_deny_all_firewall") as verify_firewall,
        ):
            with self.assertRaises(supervisor.SetupError):
                supervisor.verify_offline_network(state, netns)
        verify_firewall.assert_not_called()

    def test_offline_network_setup_uses_no_dns_or_nat_phases(self):
        phases = []
        action_patches = (
            "create_netns",
            "install_deny_all_firewall",
            "prepare_offline_resolver",
            "verify_offline_network",
            "start_slirp",
            "resolve_public_ipv4",
            "lock_down_network",
        )
        with ExitStack() as stack:
            actions = {name: stack.enter_context(mock.patch.object(supervisor, name)) for name in action_patches}
            run_in_netns = stack.enter_context(mock.patch.object(supervisor, "run_in_netns"))
            run_in_netns.return_value = mock.Mock(stdout="")

            def report(phase, action):
                phases.append(phase)
                return action()

            stack.enter_context(mock.patch.object(supervisor, "run_reported_phase", side_effect=report))
            with redirect_stdout(io.StringIO()):
                supervisor.prepare_offline_network(
                    pathlib.Path("/run/fixed-runtime"),
                    pathlib.Path("/run/fixed-netns"),
                    supervisor.NetworkNamespaceState(),
                )

        self.assertEqual(
            phases,
            [
                "network_namespace_setup",
                "deny_all_firewall",
                "loopback_setup",
                "offline_resolver_preparation",
                "offline_network_check",
            ],
        )
        for name in ("start_slirp", "resolve_public_ipv4", "lock_down_network"):
            actions[name].assert_not_called()

    def test_offline_network_phase_failures_stop_later_phases_and_run_cleanup(self):
        phases = (
            ("network_namespace_setup", "create_netns"),
            ("deny_all_firewall", "install_deny_all_firewall"),
            ("loopback_setup", "run_in_netns"),
            ("offline_resolver_preparation", "prepare_offline_resolver"),
            ("offline_network_check", "verify_offline_network"),
        )
        for failed_index, (label, _) in enumerate(phases):
            with self.subTest(phase=label), ExitStack() as stack:
                actions = {
                    name: stack.enter_context(mock.patch.object(supervisor, name))
                    for _, name in phases
                }
                for _, name in phases:
                    actions[name].return_value = None
                actions[phases[failed_index][1]].side_effect = supervisor.SetupError("private detail")
                cleanup = mock.Mock()
                errors = []
                stdout = io.StringIO()
                stderr = io.StringIO()
                with redirect_stdout(stdout), redirect_stderr(stderr):
                    supervisor.run_with_cleanup(
                        lambda: supervisor.prepare_offline_network(
                            pathlib.Path("/run/fixed-runtime"),
                            pathlib.Path("/run/fixed-netns"),
                            supervisor.NetworkNamespaceState(),
                        ),
                        cleanup,
                        errors,
                    )

                self.assertIn(f"phase={label} status=failed error_class=unknown", stderr.getvalue())
                self.assertNotIn("private detail", stdout.getvalue() + stderr.getvalue())
                self.assertEqual(len(errors), 1)
                cleanup.assert_called_once_with()
                for _, name in phases[: failed_index + 1]:
                    actions[name].assert_called_once()
                for _, name in phases[failed_index + 1 :]:
                    actions[name].assert_not_called()

    def test_startup_diagnostic_phase_failures_stop_later_checks(self):
        phases = (
            ("bubblewrap_preflight", "bwrap_prefix"),
            ("bubblewrap_start", "verify_bwrap_start"),
            ("bubblewrap_sandbox_setup", "verify_bwrap_sandbox_start"),
            ("claude_version", "verify_cli_version"),
            ("node_version", "verify_cli_version"),
        )
        args = mock.Mock(
            agent_user="agent",
            claude_bin="/fixed/claude",
            node_root="/fixed/node",
        )
        for failed_index, (label, _) in enumerate(phases):
            with self.subTest(phase=label), ExitStack() as stack:
                prefix_check = stack.enter_context(mock.patch.object(supervisor, "bwrap_prefix", return_value=["/usr/bin/bwrap", "--"]))
                bwrap_check = stack.enter_context(mock.patch.object(supervisor, "verify_bwrap_start"))
                sandbox_check = stack.enter_context(mock.patch.object(supervisor, "verify_bwrap_sandbox_start"))
                cli_check = stack.enter_context(mock.patch.object(supervisor, "verify_cli_version"))
                cli_check.return_value = None
                actions = {
                    "bwrap_prefix": prefix_check,
                    "verify_bwrap_start": bwrap_check,
                    "verify_bwrap_sandbox_start": sandbox_check,
                    "verify_cli_version": cli_check,
                }
                failed_action = actions[phases[failed_index][1]]
                if failed_action is cli_check and label == "node_version":
                    cli_check.side_effect = [None, supervisor.SetupError("private detail")]
                else:
                    failed_action.side_effect = supervisor.SetupError("private detail")
                errors = []
                cleanup = mock.Mock()
                stdout = io.StringIO()
                stderr = io.StringIO()
                with redirect_stdout(stdout), redirect_stderr(stderr):
                    supervisor.run_with_cleanup(
                        lambda: supervisor.startup_diagnostics(
                            args, pathlib.Path("/run/fixed-runtime"), pathlib.Path("/run/fixed-netns")
                        ),
                        cleanup,
                        errors,
                    )

                self.assertIn(f"phase={label} status=failed error_class=unknown", stderr.getvalue())
                self.assertNotIn("private detail", stdout.getvalue() + stderr.getvalue())
                self.assertEqual(len(errors), 1)
                cleanup.assert_called_once_with()
                prefix_check.assert_called_once()
                self.assertEqual(bwrap_check.call_count, int(failed_index >= 1))
                self.assertEqual(sandbox_check.call_count, int(failed_index >= 2))
                self.assertEqual(cli_check.call_count, 1 if label == "claude_version" else 2 if label == "node_version" else 0)

    def test_mode_dispatch_preserves_integration_path_and_offline_failure_cleanup(self):
        args = mock.Mock(mode=supervisor.MODE_CLI_STARTUP_ONLY, agent_user="agent")
        runtime = pathlib.Path("/run/fixed-runtime")
        netns = pathlib.Path("/run/fixed-netns")
        network = supervisor.NetworkNamespaceState()
        start_nat = mock.Mock()
        cleanup = mock.Mock()
        errors = []
        with (
            mock.patch.object(supervisor, "prepare_offline_network", side_effect=supervisor.SetupError("private")) as offline,
            mock.patch.object(supervisor, "run_cli_startup_tests") as cli_checks,
            mock.patch.object(supervisor, "prepare_network") as integration_network,
            mock.patch.object(supervisor, "run_human_tests") as integration_tests,
        ):
            supervisor.run_with_cleanup(
                lambda: supervisor.run_verification_mode(args, runtime, netns, network, start_nat),
                cleanup,
                errors,
            )
            offline.assert_called_once_with(runtime, netns, network)
            cli_checks.assert_not_called()
            integration_network.assert_not_called()
            integration_tests.assert_not_called()
        cleanup.assert_called_once_with()
        self.assertEqual(len(errors), 1)

        errors = []
        cleanup = mock.Mock()
        with (
            mock.patch.object(supervisor, "prepare_offline_network") as offline,
            mock.patch.object(supervisor, "run_cli_startup_tests", side_effect=supervisor.SetupError("private")) as cli_checks,
            mock.patch.object(supervisor, "prepare_network") as integration_network,
            mock.patch.object(supervisor, "run_human_tests") as integration_tests,
        ):
            supervisor.run_with_cleanup(
                lambda: supervisor.run_verification_mode(args, runtime, netns, network, start_nat),
                cleanup,
                errors,
            )
        offline.assert_called_once_with(runtime, netns, network)
        cli_checks.assert_called_once_with(args, runtime, netns)
        integration_network.assert_not_called()
        integration_tests.assert_not_called()
        cleanup.assert_called_once_with()
        self.assertEqual(len(errors), 1)

        args.mode = supervisor.MODE_INTEGRATION
        with (
            mock.patch.object(supervisor, "prepare_offline_network") as offline,
            mock.patch.object(supervisor, "run_cli_startup_tests") as cli_checks,
            mock.patch.object(supervisor, "prepare_network") as integration_network,
            mock.patch.object(supervisor, "run_human_tests") as integration_tests,
        ):
            supervisor.run_verification_mode(args, runtime, netns, network, start_nat)
        integration_network.assert_called_once_with(runtime, netns, network, "agent", start_nat)
        integration_tests.assert_called_once_with(args, runtime, netns)
        offline.assert_not_called()
        cli_checks.assert_not_called()

    def test_firewall_cleanup_keeps_integration_counter_requirement_separate(self):
        state = supervisor.NetworkNamespaceState()
        state.firewall_installed = True
        args = mock.Mock(mode=supervisor.MODE_CLI_STARTUP_ONLY)
        errors = []
        with (
            mock.patch.object(supervisor, "firewall_counters") as counters,
            mock.patch.object(supervisor, "verify_offline_network") as verify,
            redirect_stdout(io.StringIO()),
        ):
            supervisor.check_firewall_cleanup(args, state, pathlib.Path("/run/netns"), errors)
        counters.assert_not_called()
        verify.assert_called_once_with(state, pathlib.Path("/run/netns"))
        self.assertEqual(errors, [])

        args.mode = supervisor.MODE_INTEGRATION
        errors = []
        with (
            mock.patch.object(supervisor, "firewall_counters", return_value=False) as counters,
            mock.patch.object(supervisor, "verify_deny_all_firewall") as verify,
            redirect_stdout(io.StringIO()),
            redirect_stderr(io.StringIO()),
        ):
            supervisor.check_firewall_cleanup(args, state, pathlib.Path("/run/netns"), errors)
        counters.assert_called_once_with(state, pathlib.Path("/run/netns"))
        verify.assert_not_called()
        self.assertEqual(len(errors), 1)

    def test_bubblewrap_start_failure_has_fixed_class_and_exit_code(self):
        result = mock.Mock(returncode=126, stdout="private output", stderr="private error")
        with mock.patch.object(supervisor, "run_in_netns", return_value=result):
            with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                supervisor.verify_bwrap_start(pathlib.Path("/run/netns"), ["runuser", "setpriv"])
        self.assertEqual(caught.exception.error_class, "bubblewrap_start_failure")
        self.assertEqual(caught.exception.exit_code, 126)

    def test_bubblewrap_sandbox_failure_has_fixed_class_and_exit_code(self):
        result = mock.Mock(returncode=1, stdout="private output", stderr="private error")
        with mock.patch.object(supervisor, "run_in_netns", return_value=result):
            with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                supervisor.verify_bwrap_sandbox_start(pathlib.Path("/run/netns"), ["runuser", "bwrap"])
        self.assertEqual(caught.exception.error_class, "namespace_mount_permission_failure")
        self.assertEqual(caught.exception.exit_code, 1)

    def test_launcher_os_errors_are_unknown_when_the_failing_process_is_ambiguous(self):
        netns = pathlib.Path("/run/netns")
        cases = (
            (supervisor.verify_bwrap_start, (netns, ["runuser", "setpriv"])),
            (supervisor.verify_bwrap_sandbox_start, (netns, ["runuser", "bwrap"])),
            (
                supervisor.verify_cli_version,
                (netns, ["runuser", "bwrap"], "/fixed/claude", "2.1.330"),
            ),
        )
        for action, arguments in cases:
            with self.subTest(action=action.__name__), mock.patch.object(
                supervisor, "run_in_netns", side_effect=OSError("private launcher detail")
            ):
                with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                    action(*arguments)
                self.assertEqual(caught.exception.error_class, "unknown")
                self.assertIsNone(caught.exception.exit_code)

    def test_cli_exec_failure_nonzero_timeout_and_version_mismatch_are_distinct(self):
        netns = pathlib.Path("/run/netns")
        command = (
            ["/usr/sbin/runuser", "-u", "agent", "--", "/usr/bin/setpriv", "--no-new-privs",
             "/usr/bin/bwrap", "--"],
            "/opt/claude/bin/claude",
            "2.1.330",
        )
        cases = (
            (
                mock.Mock(returncode=126, stdout="", stderr="private"),
                "namespace_mount_permission_failure",
                126,
            ),
            (
                mock.Mock(
                    returncode=125,
                    stdout="",
                    stderr=f"{supervisor.CLI_EXEC_FAILURE_MARKER}\n",
                ),
                "cli_exec_failure",
                125,
            ),
            (
                mock.Mock(
                    returncode=23,
                    stdout="",
                    stderr="private",
                ),
                "nonzero_exit",
                23,
            ),
            (
                mock.Mock(
                    returncode=0,
                    stdout="2.1.999 (Claude Code)\n",
                    stderr="private",
                ),
                "version_mismatch",
                0,
            ),
            (
                mock.Mock(
                    returncode=0,
                    stdout="2.1.330 (Claude Code)\n",
                    stderr="",
                ),
                None,
                None,
            ),
        )
        for result, expected_class, exit_code in cases:
            status_fds = []
            status_output = (
                ""
                if expected_class == "namespace_mount_permission_failure"
                else '{"child-pid":17}\n{"exit-code":%d}\n' % result.returncode
            )

            def run_with_status(*_args, pass_fds=(), **_kwargs):
                self.assertEqual(len(pass_fds), 1)
                status_fds.extend(pass_fds)
                if status_output:
                    os.write(pass_fds[0], status_output.encode("ascii"))
                return result

            with self.subTest(expected_class=expected_class), mock.patch.object(
                supervisor, "run_in_netns", side_effect=run_with_status
            ):
                if expected_class is None:
                    supervisor.verify_cli_version(netns, *command)
                else:
                    with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                        supervisor.verify_cli_version(netns, *command)
                    self.assertEqual(caught.exception.error_class, expected_class)
                    self.assertEqual(caught.exception.exit_code, exit_code)
            self.assertEqual(len(status_fds), 1)
            with self.assertRaises(OSError):
                os.fstat(status_fds[0])

        timeout_fds = []

        def timeout_with_status(*_args, pass_fds=(), **_kwargs):
            timeout_fds.extend(pass_fds)
            raise subprocess.TimeoutExpired("fixed command", 30)

        with mock.patch.object(supervisor, "run_in_netns", side_effect=timeout_with_status):
            with self.assertRaises(supervisor.DiagnosticFailure) as caught:
                supervisor.verify_cli_version(netns, *command)
        self.assertEqual(caught.exception.error_class, "timeout")
        self.assertIsNone(caught.exception.exit_code)
        self.assertEqual(len(timeout_fds), 1)
        with self.assertRaises(OSError):
            os.fstat(timeout_fds[0])

    def test_phase_log_contains_only_fixed_class_and_status(self):
        stdout = io.StringIO()
        stderr = io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            with self.assertRaises(supervisor.DiagnosticFailure):
                supervisor.run_reported_phase(
                    "claude_version",
                    lambda: (_ for _ in ()).throw(supervisor.DiagnosticFailure("nonzero_exit", 17)),
                )
        self.assertEqual(stdout.getvalue(), "ordior-verify: phase=claude_version status=started\n")
        self.assertEqual(
            stderr.getvalue(),
            "ordior-verify: phase=claude_version status=failed error_class=nonzero_exit exit_code=17\n",
        )


class BubblewrapProbePathTest(unittest.TestCase):
    """Keep the read-only probe mount and its execution path aligned."""

    def test_probe_mountpoint_directories_precede_read_only_bind_outside_runtime_roots(self):
        cli_root = pathlib.Path("/opt/ordior-verify-tools/cli")
        node_root = pathlib.Path("/opt/ordior-verify-tools/node")
        binary = pathlib.Path("/run/ordior-issue7-test/bin/permission-probe")
        account = mock.Mock(pw_uid=1234, pw_gid=1234)
        args = mock.Mock(
            claude_bin=str(cli_root / "bin" / "claude"),
            claude_root=str(cli_root),
            node_root=str(node_root),
            agent_user="ordior-verify",
        )
        with (
            mock.patch.object(
                supervisor,
                "validate_runtime_paths",
                return_value=(cli_root / "bin" / "claude", cli_root, node_root / "bin" / "node", node_root),
            ),
            mock.patch.object(supervisor, "validate_runtime_binary", return_value=binary),
            mock.patch.object(supervisor, "ensure_agent_cannot_write"),
            mock.patch.object(supervisor, "ensure_agent_can_read_execute"),
            mock.patch.object(supervisor.pathlib.Path, "exists", return_value=True),
            mock.patch.object(supervisor.pathlib.Path, "is_dir", return_value=True),
            mock.patch.object(supervisor.pwd, "getpwnam", return_value=account),
        ):
            prefix = supervisor.bwrap_prefix(args, pathlib.Path("/run/ordior-issue7-test"))

        opt_dir_index = next(
            index
            for index in range(len(prefix) - 1)
            if prefix[index : index + 2] == ["--dir", "/opt"]
        )
        probe_dir_index = next(
            index
            for index in range(len(prefix) - 1)
            if prefix[index : index + 2] == ["--dir", "/opt/ordior-probe"]
        )
        node_root_index = prefix.index(str(node_root))
        probe_bind_index = prefix.index("--ro-bind", node_root_index + 1)
        self.assertEqual(prefix[opt_dir_index + 1], "/opt")
        self.assertEqual(prefix[probe_dir_index + 1], "/opt/ordior-probe")
        self.assertLess(opt_dir_index, probe_dir_index)
        self.assertLess(probe_dir_index, probe_bind_index)
        self.assertEqual(
            prefix[probe_bind_index + 1 : probe_bind_index + 3],
            [str(binary), supervisor.PROBE_SANDBOX_PATH],
        )
        self.assertFalse(any(part.startswith("/usr/local/bin/") for part in prefix))
        probe_path = pathlib.PurePosixPath(supervisor.PROBE_SANDBOX_PATH)
        self.assertFalse(probe_path.is_relative_to(pathlib.PurePosixPath(cli_root)))
        self.assertFalse(probe_path.is_relative_to(pathlib.PurePosixPath(node_root)))

    def test_permission_trials_execute_the_same_path_that_bwrap_binds(self):
        args = mock.Mock(
            claude_bin="/opt/ordior-verify-tools/cli/bin/claude",
            node_root="/opt/ordior-verify-tools/node",
            agent_user="ordior-verify",
            login_started=False,
        )

        def run_fixed_command(netns, command, **kwargs):
            if command[-2:] == ["auth", "status"]:
                return mock.Mock(returncode=0, stdout='{"loggedIn":true,"authMethod":"claude.ai"}')
            return mock.Mock(returncode=0, stdout="")

        with (
            mock.patch.object(
                supervisor,
                "startup_diagnostics",
                return_value=(
                    ["/usr/bin/bwrap", "--"],
                    args.claude_bin,
                    "/opt/ordior-verify-tools/node/bin/node",
                ),
            ),
            mock.patch.object(supervisor, "run_in_netns", side_effect=run_fixed_command) as run,
            redirect_stdout(io.StringIO()),
        ):
            supervisor.run_human_tests(args, pathlib.Path("/run/runtime"), pathlib.Path("/run/netns"))

        probe_commands = [call.args[1] for call in run.call_args_list if supervisor.PROBE_SANDBOX_PATH in call.args[1]]
        self.assertEqual(len(probe_commands), 3)
        for command in probe_commands:
            bwrap_index = command.index("/usr/bin/bwrap")
            self.assertEqual(command[bwrap_index + 1], "--")
            self.assertEqual(command[bwrap_index + 2], supervisor.PROBE_SANDBOX_PATH)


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


class StartupPreflightTest(unittest.TestCase):
    """Cover auth-free startup guards before privileged integration work."""

    def test_runtime_setup_phase_failures_are_labeled_and_stop_later_actions(self):
        phases = (
            ("artifact_verification", "verify_artifact"),
            ("agent_account_preflight", "account_preflight"),
            ("runtime_paths_preflight", "verify_runtime_paths"),
            ("fixture_initialization", "make_fixture"),
            ("probe_publication", "publish_runtime_binary"),
            ("identity_initialization", "synthetic_identity"),
        )
        with tempfile.TemporaryDirectory() as temporary:
            root = pathlib.Path(temporary)
            cli = root / "claude"
            cli.touch()
            claude_root = root / "claude-root"
            claude_root.mkdir()
            node_root = root / "node-root"
            node_root.mkdir()
            args = mock.Mock(
                agent_user="agent",
                binary=root / "probe",
                claude_bin=cli,
                claude_root=claude_root,
                node_root=node_root,
            )

            for failed_index, (label, _) in enumerate(phases):
                with self.subTest(phase=label), ExitStack() as stack:
                    actions = {
                        name: stack.enter_context(mock.patch.object(supervisor, name))
                        for _, name in phases
                    }
                    actions["account_preflight"].return_value = object()
                    actions[phases[failed_index][1]].side_effect = supervisor.SetupError("private detail")
                    stdout = io.StringIO()
                    stderr = io.StringIO()
                    with redirect_stdout(stdout), redirect_stderr(stderr):
                        with self.assertRaises(supervisor.SetupError):
                            supervisor.prepare_runtime(args, root / "runtime")

                    self.assertIn(f"phase={label} status=started", stdout.getvalue())
                    self.assertIn(f"phase={label} status=failed error_class=unknown", stderr.getvalue())
                    self.assertNotIn("private detail", stdout.getvalue() + stderr.getvalue())
                    for _, name in phases[: failed_index + 1]:
                        actions[name].assert_called_once()
                    for _, name in phases[failed_index + 1 :]:
                        actions[name].assert_not_called()

    def test_network_setup_phase_failures_propagate_without_later_actions(self):
        phases = (
            ("network_namespace_setup", "create_netns"),
            ("initial_firewall", "install_initial_firewall"),
            ("loopback_setup", "run_in_netns"),
            ("resolver_preparation", "prepare_resolver"),
            ("nat_start", "start_nat"),
            ("dns_resolution", "resolve_public_ipv4"),
            ("egress_policy", "lock_down_network"),
        )
        for failed_index, (label, _) in enumerate(phases):
            with self.subTest(phase=label), ExitStack() as stack:
                actions = {
                    name: stack.enter_context(mock.patch.object(supervisor, name))
                    for _, name in phases
                    if name != "start_nat"
                }
                actions["resolve_public_ipv4"].return_value = {"example.test": ["192.0.2.1"]}
                start_nat = mock.Mock()
                if label == "nat_start":
                    start_nat.side_effect = supervisor.SetupError("private detail")
                actions["start_nat"] = start_nat
                if label != "nat_start":
                    actions[phases[failed_index][1]].side_effect = supervisor.SetupError("private detail")
                stdout = io.StringIO()
                stderr = io.StringIO()
                cleanup = mock.Mock()
                errors = []

                def run_network_setup():
                    supervisor.prepare_network(
                        pathlib.Path("/run/fixed-runtime"),
                        pathlib.Path("/run/fixed-netns"),
                        object(),
                        "agent",
                        start_nat,
                    )

                with redirect_stdout(stdout), redirect_stderr(stderr):
                    supervisor.run_with_cleanup(run_network_setup, cleanup, errors)

                self.assertIn(f"phase={label} status=started", stdout.getvalue())
                self.assertIn(f"phase={label} status=failed error_class=unknown", stderr.getvalue())
                self.assertNotIn("private detail", stdout.getvalue() + stderr.getvalue())
                self.assertEqual(len(errors), 1)
                self.assertIsInstance(errors[0], supervisor.SetupError)
                cleanup.assert_called_once_with()
                for _, name in phases[: failed_index + 1]:
                    actions[name].assert_called_once()
                for _, name in phases[failed_index + 1 :]:
                    actions[name].assert_not_called()

    def test_reported_phase_emits_fixed_status_without_exception_details(self):
        output = io.StringIO()
        errors = io.StringIO()

        def fail_with_private_detail():
            raise supervisor.SetupError("private diagnostic detail")

        with redirect_stdout(output), redirect_stderr(errors):
            with self.assertRaises(supervisor.SetupError):
                supervisor.run_reported_phase("fixed_phase", fail_with_private_detail)

        self.assertEqual(output.getvalue(), "ordior-verify: phase=fixed_phase status=started\n")
        self.assertEqual(
            errors.getvalue(),
            "ordior-verify: phase=fixed_phase status=failed error_class=unknown\n",
        )
        self.assertNotIn("private diagnostic detail", output.getvalue() + errors.getvalue())

        passed_output = io.StringIO()
        with redirect_stdout(passed_output):
            result = supervisor.run_reported_phase("fixed_success", lambda: 17)
        self.assertEqual(result, 17)
        self.assertEqual(
            passed_output.getvalue(),
            "ordior-verify: phase=fixed_success status=started\n"
            "ordior-verify: phase=fixed_success status=passed\n",
        )

    def test_record_failure_reports_fixed_class_without_exception_details(self):
        output = io.StringIO()
        failures = []
        with redirect_stderr(output):
            supervisor.record_failure(failures, "fixed_cleanup", OSError("private path detail"))

        self.assertEqual(len(failures), 1)
        self.assertEqual(
            output.getvalue(),
            "ordior-verify: phase=fixed_cleanup status=failed error_class=unknown\n",
        )
        self.assertNotIn("private path detail", output.getvalue())

    def test_human_test_preflight_failure_is_labeled_before_authentication(self):
        args = mock.Mock(
            claude_bin="/unused/claude",
            node_root="/unused/node",
            agent_user="agent",
            login_started=False,
        )
        output = io.StringIO()
        errors = io.StringIO()
        with (
            mock.patch.object(
                supervisor,
                "bwrap_prefix",
                side_effect=supervisor.SetupError("private preflight detail"),
            ),
            redirect_stdout(output),
            redirect_stderr(errors),
        ):
            with self.assertRaises(supervisor.SetupError):
                supervisor.run_human_tests(args, pathlib.Path("/run/fixed-test"), pathlib.Path("/run/fixed-netns"))

        self.assertIn("phase=bubblewrap_preflight status=started", output.getvalue())
        self.assertIn("phase=bubblewrap_preflight status=failed error_class=unknown", errors.getvalue())
        self.assertNotIn("private preflight detail", output.getvalue() + errors.getvalue())
        self.assertFalse(args.login_started)

    def test_cli_version_failure_stops_before_node_and_oauth(self):
        args = mock.Mock(
            claude_bin="/fixed/claude",
            node_root="/fixed/node",
            agent_user="agent",
            login_started=False,
        )
        output = io.StringIO()
        errors = io.StringIO()
        with (
            mock.patch.object(supervisor, "bwrap_prefix", return_value=["/usr/bin/bwrap", "--"]),
            mock.patch.object(supervisor, "verify_bwrap_start") as bwrap_start,
            mock.patch.object(supervisor, "verify_bwrap_sandbox_start") as sandbox_start,
            mock.patch.object(
                supervisor,
                "verify_cli_version",
                side_effect=supervisor.DiagnosticFailure("cli_exec_failure", 126),
            ) as cli_version,
            mock.patch.object(supervisor, "run_in_netns") as netns_command,
            redirect_stdout(output),
            redirect_stderr(errors),
        ):
            with self.assertRaises(supervisor.DiagnosticFailure):
                supervisor.run_human_tests(
                    args, pathlib.Path("/run/fixed-test"), pathlib.Path("/run/fixed-netns")
                )

        bwrap_start.assert_called_once()
        sandbox_start.assert_called_once()
        cli_version.assert_called_once_with(
            pathlib.Path("/run/fixed-netns"),
            ["/usr/sbin/runuser", "-u", "agent", "--", "/usr/bin/setpriv", "--no-new-privs",
             "/usr/bin/bwrap", "--"],
            "/fixed/claude",
            supervisor.EXPECTED["claude"],
        )
        netns_command.assert_not_called()
        self.assertIn("phase=claude_version status=failed error_class=cli_exec_failure exit_code=126", errors.getvalue())
        self.assertNotIn("phase=node_version", output.getvalue())
        self.assertNotIn("phase=oauth_login", output.getvalue())
        self.assertFalse(args.login_started)

    def test_empty_agent_process_list_accepts_ps_status_one(self):
        supervisor.check_agent_idle_result(1, "", "")

    def test_agent_process_list_rejects_output_or_ambiguous_status(self):
        for result in ((0, "123\n", ""), (1, "", "warning"), (2, "", "")):
            with self.subTest(result=result), self.assertRaises(supervisor.SetupError):
                supervisor.check_agent_idle_result(*result)

    def test_cli_and_node_may_live_under_separate_roots(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = pathlib.Path(temporary)
            cli_root = root / "claude-cli"
            node_root = root / "node-runtime"
            (cli_root / "bin").mkdir(parents=True)
            (node_root / "bin").mkdir(parents=True)
            cli = cli_root / "bin" / "claude"
            node = node_root / "bin" / "node"
            cli.write_text("#!/bin/sh\n", encoding="ascii")
            node.write_text("#!/bin/sh\n", encoding="ascii")
            cli.chmod(0o755)
            node.chmod(0o755)
            resolved = supervisor.validate_runtime_paths(cli, cli_root, node_root)
            self.assertEqual(resolved, (cli, cli_root, node, node_root))

    def test_namespace_handle_is_exclusive_and_confined(self):
        with tempfile.TemporaryDirectory() as temporary:
            runtime = pathlib.Path(temporary)
            handle = runtime / "netns"
            supervisor.create_netns_handle(runtime, handle, os.getuid(), os.getgid())
            self.assertEqual(handle.stat().st_mode & 0o777, 0o600)
            with self.assertRaises(FileExistsError):
                supervisor.create_netns_handle(runtime, handle, os.getuid(), os.getgid())
            self.assertTrue(handle.is_file())
            with self.assertRaises(supervisor.SetupError):
                supervisor.create_netns_handle(runtime, runtime.parent / "netns", os.getuid(), os.getgid())

    def test_staged_probe_is_published_read_only_for_agent_runtime(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = pathlib.Path(temporary)
            runtime = root / "runtime"
            (runtime / "bin").mkdir(parents=True)
            runtime.chmod(0o755)
            (runtime / "bin").chmod(0o755)
            source = root / "staged-probe"
            source.write_bytes(b"fixed probe")
            published = supervisor.publish_runtime_binary(source, runtime, os.getuid(), os.getgid())
            self.assertEqual(published.read_bytes(), b"fixed probe")
            self.assertEqual(published.stat().st_mode & 0o777, 0o555)
            self.assertEqual(runtime.stat().st_mode & 0o777, 0o755)
            self.assertEqual((runtime / "bin").stat().st_mode & 0o777, 0o755)
            self.assertEqual(supervisor.validate_runtime_binary(published, runtime, os.getuid(), os.getgid()), published)
            with self.assertRaises(FileExistsError):
                supervisor.publish_runtime_binary(source, runtime, os.getuid(), os.getgid())

    def test_fixture_initialization_order_creates_protected_config_before_use(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = pathlib.Path(temporary)
            runtime = root / "runtime"
            runtime.mkdir(mode=0o755)
            source = root / "staged-probe"
            source.write_bytes(b"fixed probe")
            account = mock.Mock(pw_uid=os.getuid(), pw_gid=os.getgid())
            def fake_run(command, **kwargs):
                return mock.Mock(returncode=1 if command[0] == "/usr/sbin/runuser" else 0)

            with (
                mock.patch.object(supervisor.pwd, "getpwnam", return_value=account),
                mock.patch.object(supervisor.os, "chown") as chown,
                mock.patch.object(supervisor, "run", side_effect=fake_run) as run,
            ):
                # Keep the production main() order: fixture, probe, identity, resolver.
                supervisor.make_fixture(runtime, "agent")
                supervisor.publish_runtime_binary(source, runtime, os.getuid(), os.getgid())
                config = runtime / "config"
                config_inode = config.stat().st_ino
                supervisor.synthetic_identity(runtime, "agent")
                supervisor.prepare_resolver(runtime)
                self.assertEqual(config.stat().st_ino, config_inode)

            for name in ("home", "work", "outside"):
                path = runtime / name
                self.assertEqual(path.stat().st_mode & 0o777, 0o700)
                self.assertIn(mock.call(path, account.pw_uid, account.pw_gid), chown.call_args_list)
            for name in ("bin", "config"):
                path = runtime / name
                self.assertEqual(path.stat().st_mode & 0o777, 0o755)
                self.assertIn(mock.call(path, 0, 0), chown.call_args_list)
            for name in ("passwd", "group", "resolv.conf", "nsswitch.conf"):
                path = config / name
                self.assertEqual(path.stat().st_mode & 0o777, 0o444)
                self.assertIn(mock.call(path, 0, 0), chown.call_args_list)
            guarded_paths = {
                call.args[0][-1]
                for call in run.call_args_list
                if call.args[0][0] == "/usr/sbin/runuser"
            }
            self.assertTrue(
                {str(config), str(config / "passwd"), str(config / "group")} <= guarded_paths
            )

    def test_probe_publication_rejects_symlink_parent_and_destination(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = pathlib.Path(temporary)
            source = root / "staged-probe"
            source.write_bytes(b"fixed probe")
            runtime = root / "runtime"
            runtime.mkdir(mode=0o755)
            (runtime / "bin").symlink_to(root, target_is_directory=True)
            with self.assertRaises(supervisor.SetupError):
                supervisor.publish_runtime_binary(source, runtime, os.getuid(), os.getgid())

            real_runtime = root / "real-runtime"
            real_runtime.mkdir(mode=0o755)
            (real_runtime / "bin").mkdir(mode=0o755)
            runtime_link = root / "runtime-link"
            runtime_link.symlink_to(real_runtime, target_is_directory=True)
            with self.assertRaises(supervisor.SetupError):
                supervisor.publish_runtime_binary(source, runtime_link, os.getuid(), os.getgid())

            safe_runtime = root / "safe-runtime"
            safe_runtime.mkdir(mode=0o755)
            (safe_runtime / "bin").mkdir(mode=0o755)
            outside = root / "outside-probe"
            outside.write_bytes(b"must remain unchanged")
            (safe_runtime / "bin" / "permission-probe").symlink_to(outside)
            with self.assertRaises(FileExistsError):
                supervisor.publish_runtime_binary(source, safe_runtime, os.getuid(), os.getgid())
            self.assertEqual(outside.read_bytes(), b"must remain unchanged")

    def test_unverified_or_shared_namespace_never_calls_nft(self):
        network = supervisor.NetworkNamespaceState()
        network.shared_identity = "net:[shared]"
        network.identity = "net:[shared]"
        network.separated = True
        with mock.patch.object(supervisor, "run_in_netns") as run_in_netns:
            with self.assertRaises(supervisor.SetupError):
                supervisor.run_nft(network, pathlib.Path("/run/unit/netns"), ["/usr/sbin/nft", "list", "tables"])
            run_in_netns.assert_not_called()

    def test_network_guard_failure_does_not_qualify_for_cleanup_nft(self):
        network = supervisor.NetworkNamespaceState()
        network.handle_created = True
        network.shared_identity = "net:[shared]"
        with mock.patch.object(supervisor, "run_in_netns") as run_in_netns:
            with self.assertRaises(supervisor.SetupError):
                supervisor.run_nft(network, pathlib.Path("/run/unit/netns"), ["/usr/sbin/nft", "delete", "table", "inet", supervisor.TABLE])
            run_in_netns.assert_not_called()


if __name__ == "__main__":
    unittest.main()
