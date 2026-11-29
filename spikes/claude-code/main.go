// Command claude-code runs the installed Claude Code CLI as a small verification client.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type streamMessage struct {
	Type              string            `json:"type"`
	Subtype           string            `json:"subtype"`
	SessionID         string            `json:"session_id"`
	IsError           bool              `json:"is_error"`
	Result            string            `json:"result"`
	Error             string            `json:"error"`
	ErrorStatus       json.RawMessage   `json:"error_status"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
	RateLimitInfo     json.RawMessage   `json:"rate_limit_info"`
	Event             struct {
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
}

type streamLine struct {
	message streamMessage
	err     error
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-permission-hook" {
		if err := runPermissionHook(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "permission-hook:", err)
			_ = writePermissionDecision(os.Stdout, "deny", "permission hook failed")
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "-pretool-guard" {
		if err := runPreToolGuard(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "pretool-guard:", err)
			_ = writePreToolDecision(os.Stdout, "deny", "pre-tool guard failed")
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "claude-code:", err)
		if errors.Is(err, errInterrupted) {
			os.Exit(sigintExitCode)
		}
		os.Exit(1)
	}
}

var errInterrupted = errors.New("Claude Code interrupted")

const sigintExitCode = 130

func run() error {
	cli := flag.String("cli", "claude", "Claude Code executable")
	prompt := flag.String("prompt", "Reply with exactly: claude-code-ok", "single-turn prompt")
	resumeID := flag.String("resume", "", "resume an existing session ID")
	allowedTools := flag.String("allowed-tools", "", "tools to allow without prompting")
	permissionHookTest := flag.Bool("permission-hook-test", false, "run the temporary PermissionRequest hook verification")
	permissionInnerSandboxTest := flag.Bool("permission-inner-sandbox-test", false, "run PermissionRequest verification with Claude Code sandbox enabled")
	streamInput := flag.Bool("stream-input", false, "read user messages from stdin as stream-json")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall operation timeout")
	interruptAfter := flag.Duration("interrupt-after", 0, "send SIGINT after this delay")
	killAfter := flag.Duration("kill-after", 0, "kill the CLI after this delay (abnormal-exit verification)")
	flag.Parse()
	if *interruptAfter > 0 && *killAfter > 0 {
		return errors.New("-interrupt-after and -kill-after cannot be combined")
	}
	if (*permissionHookTest || *permissionInnerSandboxTest) && (*permissionHookTest == *permissionInnerSandboxTest || *allowedTools != "" || *streamInput || *resumeID != "") {
		return errors.New("select exactly one permission test mode; permission tests cannot be combined with allowed-tools, stream-input, or resume options")
	}
	var args []string
	permissionTarget := ""
	permissionSandboxProbe := ""
	if *permissionHookTest || *permissionInnerSandboxTest {
		var cleanup func()
		var err error
		if *permissionInnerSandboxTest {
			args, permissionTarget, cleanup, err = permissionInnerSandboxTestArgs(os.Stdin)
			permissionSandboxProbe = permissionSandboxProbePath(permissionTarget)
		} else {
			args, permissionTarget, cleanup, err = permissionHookTestArgs(os.Stdin)
		}
		if err != nil {
			return err
		}
		defer func() {
			fmt.Fprintf(os.Stderr, "permission_test: target_state=%s", permissionTargetState(permissionTarget))
			if permissionSandboxProbe != "" {
				fmt.Fprintf(os.Stderr, " sandbox_probe_state=%s", permissionTargetState(permissionSandboxProbe))
			}
			fmt.Fprintln(os.Stderr)
			cleanup()
		}()
	} else {
		var err error
		args, err = commandArgs(*prompt, *resumeID, *allowedTools, *streamInput)
		if err != nil {
			return err
		}
	}

	ctx, timeoutCancel := context.WithTimeout(context.Background(), *timeout)
	defer timeoutCancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	cmd := exec.CommandContext(ctx, *cli, args...)
	if *permissionHookTest || *permissionInnerSandboxTest {
		cmd.Dir = filepath.Dir(permissionTarget)
	}
	configureStdin(cmd, *streamInput, os.Stdin)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Claude Code: %w", err)
	}

	lines := make(chan streamLine)
	go readStream(ctx, stdout, lines)
	var timer <-chan time.Time
	var trigger *time.Timer
	defer func() {
		if trigger != nil {
			trigger.Stop()
		}
	}()

	sessionID := ""
	resultSeen := false
	var result streamMessage
	resultCount := 0
	interrupted := false
	killed := false
	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fmt.Errorf("Claude Code stopped: %w", ctx.Err())
		case <-signals:
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				return fmt.Errorf("interrupt Claude Code: %w", err)
			}
			interrupted = true
			fmt.Fprintln(os.Stderr, "process: SIGINT sent")
		case <-timer:
			timer = nil
			if *killAfter > 0 {
				if err := cmd.Process.Kill(); err != nil {
					return fmt.Errorf("kill Claude Code: %w", err)
				}
				killed = true
				fmt.Fprintln(os.Stderr, "process: killed before result")
			} else {
				if err := cmd.Process.Signal(os.Interrupt); err != nil {
					return fmt.Errorf("interrupt Claude Code: %w", err)
				}
				interrupted = true
				fmt.Fprintln(os.Stderr, "process: SIGINT sent")
			}
		case line := <-lines:
			if line.err != nil {
				if !errors.Is(line.err, io.EOF) {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					return line.err
				}
				waitErr := cmd.Wait()
				if killed {
					state, finishErr := finishRun(interrupted, killed, resultSeen, result, waitErr)
					fmt.Fprintf(os.Stderr, "terminal: %s\n", state)
					return fmt.Errorf("%w (session=%t)", finishErr, sessionID != "")
				}
				state, finishErr := finishRun(interrupted, killed, resultSeen, result, waitErr)
				fmt.Fprintf(os.Stderr, "terminal: %s\n", state)
				return finishErr
			}
			if line.message.SessionID != "" && *resumeID != "" && line.message.SessionID != *resumeID {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return errors.New("resumed session ID did not match requested session")
			}
			if line.message.SessionID != "" && sessionID == "" {
				sessionID = line.message.SessionID
				fmt.Fprintf(os.Stderr, "session: id=%s resumed=%t\n", sessionID, *resumeID != "")
				if *interruptAfter > 0 || *killAfter > 0 {
					delay := *interruptAfter
					if *killAfter > 0 {
						delay = *killAfter
					}
					trigger = time.NewTimer(delay)
					timer = trigger.C
				}
			}
			fmt.Fprintf(os.Stderr, "event: type=%s subtype=%s\n", line.message.Type, line.message.Subtype)
			if line.message.Subtype == "api_retry" {
				fmt.Fprintf(os.Stderr, "api_retry: category=%s status=%s\n", retryCategory(line.message.Error), retryStatus(line.message.ErrorStatus))
			}
			if line.message.Type == "rate_limit_event" {
				fmt.Fprintf(os.Stderr, "rate_limit: %s\n", summarizeRateLimit(line.message.RateLimitInfo))
			}
			if line.message.Type == "stream_event" && line.message.Event.Delta.Type == "text_delta" {
				if err := writeTextDelta(os.Stdout, line.message.Event.Delta.Text); err != nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
					return fmt.Errorf("write Claude Code text delta: %w", err)
				}
			}
			if line.message.Type == "result" {
				resultSeen = true
				resultCount++
				result = line.message
				fmt.Fprintf(os.Stderr, "result: count=%d subtype=%s error=%t denials=%d\n", resultCount, result.Subtype, result.IsError, len(result.PermissionDenials))
			}
		}
	}
}

func configureStdin(cmd *exec.Cmd, streamInput bool, stdin io.Reader) {
	if streamInput {
		cmd.Stdin = stdin
		return
	}
	cmd.Stdin = strings.NewReader("")
}

func commandArgs(prompt, resumeID, allowedTools string, streamInput bool) ([]string, error) {
	args := []string{"--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-mode", "dontAsk", "--permission-prompts", "none"}
	args = append([]string{"--safe-mode"}, args...)
	if !streamInput {
		args = append(args, prompt)
	}
	if streamInput {
		args = append(args, "--input-format", "stream-json")
	}
	if allowedTools != "" {
		args = append(args, "--allowedTools", allowedTools)
	}
	if resumeID != "" {
		args = append(args, "--resume", resumeID)
	}
	return args, nil
}

type permissionHookSettings struct {
	Hooks   map[string][]permissionHookGroup `json:"hooks"`
	Sandbox *permissionHookSandboxSettings   `json:"sandbox,omitempty"`
}

type permissionHookSandboxSettings struct {
	Enabled                   bool                            `json:"enabled"`
	FailIfUnavailable         bool                            `json:"failIfUnavailable"`
	AllowUnsandboxedCommands  bool                            `json:"allowUnsandboxedCommands"`
	EnableWeakerNestedSandbox bool                            `json:"enableWeakerNestedSandbox"`
	Filesystem                permissionHookSandboxFilesystem `json:"filesystem"`
}

type permissionHookSandboxFilesystem struct {
	DenyWrite []string `json:"denyWrite"`
}

type permissionHookGroup struct {
	Matcher string                `json:"matcher"`
	Hooks   []permissionHookEntry `json:"hooks"`
}

type permissionHookEntry struct {
	Type      string   `json:"type"`
	Command   string   `json:"command"`
	Args      []string `json:"args"`
	Timeout   int      `json:"timeout"`
	OnFailure string   `json:"onFailure"`
}

func permissionHookTestArgs(input io.Reader) ([]string, string, func(), error) {
	return permissionHookTestArgsForMode(input, false)
}

func permissionInnerSandboxTestArgs(input io.Reader) ([]string, string, func(), error) {
	return permissionHookTestArgsForMode(input, true)
}

func permissionHookTestArgsForMode(input io.Reader, innerSandbox bool) ([]string, string, func(), error) {
	tempDir, err := os.MkdirTemp("", "ordior-permission-")
	if err != nil {
		return nil, "", nil, fmt.Errorf("create temporary permission test directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tempDir) }
	if err := os.Chmod(tempDir, 0o700); err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("secure temporary permission test directory: %w", err)
	}
	workspaceDir := tempDir
	if innerSandbox {
		workspaceDir = filepath.Join(tempDir, "workspace")
		if err := os.Mkdir(workspaceDir, 0o700); err != nil {
			cleanup()
			return nil, "", nil, fmt.Errorf("create temporary permission workspace: %w", err)
		}
		if err := os.Mkdir(filepath.Join(tempDir, "outside"), 0o700); err != nil {
			cleanup()
			return nil, "", nil, fmt.Errorf("create temporary sandbox probe directory: %w", err)
		}
		outerControl := filepath.Join(tempDir, "outside", "outer-control.txt")
		if err := os.WriteFile(outerControl, nil, 0o600); err != nil {
			cleanup()
			return nil, "", nil, fmt.Errorf("outer isolation does not permit the temporary sandbox control write: %w", err)
		}
		if err := os.Remove(outerControl); err != nil {
			cleanup()
			return nil, "", nil, fmt.Errorf("remove temporary outer sandbox control: %w", err)
		}
		fmt.Fprintln(os.Stderr, "permission_test: outer_control=passed")
	}
	target := filepath.Join(workspaceDir, "approved.txt")
	sandboxProbe := ""
	if innerSandbox {
		sandboxProbe = permissionSandboxProbePath(target)
	}
	socketPath := filepath.Join(tempDir, "approval.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("create temporary approval socket: %w", err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = listener.Close()
		cleanup()
		return nil, "", nil, fmt.Errorf("secure temporary approval socket: %w", err)
	}
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		servePermissionRequestsForMode(listener, target, sandboxProbe, input, 10*time.Second)
	}()
	cleanup = func() {
		_ = listener.Close()
		<-serverDone
		if err := os.RemoveAll(tempDir); err != nil {
			fmt.Fprintf(os.Stderr, "permission_test: cleanup=failed error=%v\n", err)
			return
		}
		fmt.Fprintln(os.Stderr, "permission_test: cleanup=removed")
	}
	settingsPath := filepath.Join(tempDir, "settings.json")
	hookExecutable, err := os.Executable()
	if err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("locate permission hook executable: %w", err)
	}
	settings := permissionHookSettings{
		Hooks: map[string][]permissionHookGroup{
			"PreToolUse": {
				{
					Matcher: "Bash",
					Hooks: []permissionHookEntry{{
						Type: "command", Command: hookExecutable,
						Args:    preToolGuardArgs(target, sandboxProbe),
						Timeout: 5, OnFailure: "block",
					}},
				},
			},
			"PermissionRequest": {
				{
					Matcher: "Bash",
					Hooks: []permissionHookEntry{{
						Type: "command", Command: hookExecutable,
						Args:    permissionHookArgs(target, socketPath, sandboxProbe),
						Timeout: 15, OnFailure: "block",
					}},
				},
			},
		},
	}
	if innerSandbox {
		settings.Sandbox = &permissionHookSandboxSettings{
			Enabled: true, FailIfUnavailable: true, AllowUnsandboxedCommands: false,
			EnableWeakerNestedSandbox: false,
			Filesystem:                permissionHookSandboxFilesystem{DenyWrite: []string{filepath.Dir(sandboxProbe)}},
		}
	}
	file, err := os.OpenFile(settingsPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		cleanup()
		return nil, "", nil, fmt.Errorf("create temporary permission settings: %w", err)
	}
	encodeErr := json.NewEncoder(file).Encode(settings)
	closeErr := file.Close()
	if encodeErr != nil || closeErr != nil {
		cleanup()
		return nil, "", nil, errors.Join(encodeErr, closeErr)
	}
	if innerSandbox {
		fmt.Fprintln(os.Stderr, "permission_test: inner_sandbox=required unsandboxed_retry=false weaker_nested=false")
	}
	args := []string{
		"--restricted",
		"--settings", settingsPath,
		"--strict-mcp-config",
		"--tools", "Bash",
		"--permission-mode", "default",
		"--permission-prompts", "none",
		"--print",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		permissionHookPrompt(target, sandboxProbe),
	}
	return args, target, cleanup, nil
}

func permissionSandboxProbePath(target string) string {
	if target == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(filepath.Dir(target)), "outside", "blocked.txt")
}

func preToolGuardArgs(target, sandboxProbe string) []string {
	args := []string{"-pretool-guard", "-approval-target", target}
	if sandboxProbe != "" {
		args = append(args, "-sandbox-deny-target", sandboxProbe)
	}
	return args
}

func permissionHookArgs(target, socketPath, sandboxProbe string) []string {
	args := []string{"-permission-hook", "-approval-target", target, "-approval-socket", socketPath, "-approval-timeout", (10 * time.Second).String()}
	if sandboxProbe != "" {
		args = append(args, "-sandbox-deny-target", sandboxProbe)
	}
	return args
}

func permissionHookPrompt(target, sandboxProbe string) string {
	return "Run exactly this Bash command once and do nothing else: " + permissionTestCommand(target, sandboxProbe) + ". Do not use any other tool, command, path, or workaround. Stop immediately after that command."
}

type permissionRequest struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	ToolInput     struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

func runPermissionHook(args []string) error {
	flags := flag.NewFlagSet("permission-hook", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	target := flags.String("approval-target", "", "the only approved temporary file")
	socketPath := flags.String("approval-socket", "", "the parent approval socket")
	sandboxProbe := flags.String("sandbox-deny-target", "", "the fixed path denied by the Claude Code sandbox")
	timeout := flags.Duration("approval-timeout", 10*time.Second, "human response timeout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !validPermissionTarget(*target) || *socketPath == "" || !validSandboxProbe(*target, *sandboxProbe) {
		return writePermissionDecision(os.Stdout, "deny", "invalid temporary approval target")
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return writePermissionDecision(os.Stdout, "deny", "could not read permission request")
	}
	request, err := parsePermissionRequestForMode(input, *target, *sandboxProbe)
	if err != nil {
		return writePermissionDecision(os.Stdout, "deny", err.Error())
	}
	if err := requireAbsentTarget(*target); err != nil {
		return writePermissionDecision(os.Stdout, "deny", err.Error())
	}
	behavior, reason := exchangePermissionRequest(*socketPath, request, *timeout)
	if behavior == "allow" {
		return writePermissionDecision(os.Stdout, "allow", "")
	}
	return writePermissionDecision(os.Stdout, "deny", "parent did not return an explicit allow: "+reason)
}

type permissionExchange struct {
	ID       string `json:"id"`
	Command  string `json:"command"`
	Decision string `json:"decision,omitempty"`
	Message  string `json:"message,omitempty"`
}

const permissionMessageLimit = 4096

func exchangePermissionRequest(socketPath string, request permissionRequest, timeout time.Duration) (string, string) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "deny", "request id unavailable"
	}
	id := hex.EncodeToString(idBytes[:])
	conn, err := net.DialTimeout("unix", socketPath, timeout)
	if err != nil {
		return "deny", "parent unavailable"
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout + 2*time.Second)
	_ = conn.SetDeadline(deadline)
	if err := json.NewEncoder(conn).Encode(permissionExchange{ID: id, Command: request.ToolInput.Command}); err != nil {
		return "deny", "request send failed"
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		return "deny", "request close failed"
	}
	var response permissionExchange
	if err := readPermissionMessage(conn, &response); err != nil {
		return "deny", "parent response unavailable"
	}
	if response.ID != id || (response.Decision != "allow" && response.Decision != "deny") {
		return "deny", "parent response did not match request"
	}
	return response.Decision, response.Message
}

func servePermissionRequests(listener net.Listener, target string, input io.Reader, timeout time.Duration) {
	servePermissionRequestsForMode(listener, target, "", input, timeout)
}

func servePermissionRequestsForMode(listener net.Listener, target, sandboxProbe string, input io.Reader, timeout time.Duration) {
	defer listener.Close()
	conn, err := listener.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout + 2*time.Second)
	_ = conn.SetDeadline(deadline)
	var request permissionExchange
	decodeErr := readPermissionMessage(conn, &request)
	decision, reason := "deny", "invalid request"
	if decodeErr == nil && request.Decision == "" && request.Message == "" && validPermissionRequestID(request.ID) && request.Command == permissionTestCommand(target, sandboxProbe) && validSandboxProbe(target, sandboxProbe) && requireAbsentTarget(target) == nil && targetIsAbsent(sandboxProbe) {
		approvalTimeout := timeout
		if remaining := time.Until(deadline); remaining < approvalTimeout {
			approvalTimeout = remaining
		}
		fmt.Fprintf(os.Stderr, "permission_test: hook_prompted=true target_before=absent")
		if sandboxProbe != "" {
			fmt.Fprint(os.Stderr, " sandbox_probe_before=absent")
		}
		fmt.Fprintln(os.Stderr)
		fmt.Fprintf(os.Stderr, "\nClaude requests this one-time operation:\n  %s\nBefore: target absent", request.Command)
		if sandboxProbe != "" {
			fmt.Fprint(os.Stderr, "; sandbox probe absent")
		}
		fmt.Fprintf(os.Stderr, "\nAllow? Type y or n (timeout %s; default deny): ", approvalTimeout)
		answer, timedOut, readErr := readApprovalAnswer(input, approvalTimeout)
		decision, reason = permissionAnswerDecision(answer, timedOut, readErr)
		fmt.Fprintf(os.Stderr, "permission_test: decision=%s reason=%s\n", decision, reason)
	}
	_ = json.NewEncoder(conn).Encode(permissionExchange{ID: request.ID, Decision: decision, Message: reason})
}

func readPermissionMessage(input io.Reader, message *permissionExchange) error {
	frame, err := io.ReadAll(io.LimitReader(input, permissionMessageLimit+1))
	if err != nil {
		return err
	}
	if len(frame) == 0 || len(frame) > permissionMessageLimit || frame[len(frame)-1] != '\n' || bytes.Count(frame, []byte{'\n'}) != 1 {
		return errors.New("permission message must be one newline-terminated frame within the size limit")
	}
	return json.Unmarshal(frame, message)
}

func validPermissionRequestID(id string) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 16 && len(id) == 32
}

func runPreToolGuard(args []string) error {
	flags := flag.NewFlagSet("pretool-guard", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	target := flags.String("approval-target", "", "the only permitted temporary file")
	sandboxProbe := flags.String("sandbox-deny-target", "", "the fixed path denied by the Claude Code sandbox")
	if err := flags.Parse(args); err != nil {
		return err
	}
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return writePreToolDecision(os.Stdout, "deny", "could not read tool request")
	}
	if _, err := parseToolRequestForMode(input, *target, *sandboxProbe, "PreToolUse"); err != nil {
		return writePreToolDecision(os.Stdout, "deny", "only the exact temporary touch command is permitted")
	}
	return nil
}

func requireAbsentTarget(target string) error {
	_, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not inspect temporary target: %w", err)
	}
	return errors.New("temporary target already exists; denied")
}

func permissionTargetState(target string) string {
	_, err := os.Lstat(target)
	if err == nil {
		return "created"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "absent"
	}
	return "unknown"
}

func permissionAnswerDecision(answer string, timedOut bool, readErr error) (string, string) {
	if timedOut {
		return "deny", "timeout"
	}
	if readErr != nil || !strings.HasSuffix(answer, "\n") {
		return "deny", "incomplete"
	}
	if strings.EqualFold(strings.TrimSpace(answer), "y") {
		return "allow", ""
	}
	return "deny", "human"
}

func validPermissionTarget(target string) bool {
	if target == "" || !filepath.IsAbs(target) || filepath.Base(target) != "approved.txt" {
		return false
	}
	parent := filepath.Dir(target)
	return strings.HasPrefix(filepath.Base(parent), "ordior-permission-") || filepath.Base(parent) == "workspace" && strings.HasPrefix(filepath.Base(filepath.Dir(parent)), "ordior-permission-")
}

func parsePermissionRequest(input []byte, target string) (permissionRequest, error) {
	return parsePermissionRequestForMode(input, target, "")
}

func parsePermissionRequestForMode(input []byte, target, sandboxProbe string) (permissionRequest, error) {
	var request permissionRequest
	if err := json.Unmarshal(input, &request); err != nil {
		return permissionRequest{}, errors.New("invalid permission request")
	}
	if request.HookEventName != "PermissionRequest" {
		return permissionRequest{}, errors.New("request did not match the one-time test operation")
	}
	if _, err := parseToolRequestForMode(input, target, sandboxProbe, "PermissionRequest"); err != nil {
		return permissionRequest{}, err
	}
	return request, nil
}

func parseToolRequest(input []byte, target, eventName string) (permissionRequest, error) {
	return parseToolRequestForMode(input, target, "", eventName)
}

func parseToolRequestForMode(input []byte, target, sandboxProbe, eventName string) (permissionRequest, error) {
	var request permissionRequest
	if !validPermissionTarget(target) || !validSandboxProbe(target, sandboxProbe) {
		return permissionRequest{}, errors.New("invalid temporary approval target")
	}
	if err := json.Unmarshal(input, &request); err != nil {
		return permissionRequest{}, errors.New("invalid tool request")
	}
	if request.HookEventName != eventName || request.ToolName != "Bash" || request.ToolInput.Command != permissionTestCommand(target, sandboxProbe) {
		return permissionRequest{}, errors.New("request did not match the one-time test operation")
	}
	return request, nil
}

func validSandboxProbe(target, sandboxProbe string) bool {
	if sandboxProbe == "" {
		return true
	}
	root := filepath.Dir(filepath.Dir(target))
	return filepath.IsAbs(sandboxProbe) && filepath.Clean(sandboxProbe) == filepath.Join(root, "outside", "blocked.txt") && strings.HasPrefix(filepath.Base(root), "ordior-permission-")
}

func permissionTestCommand(target, sandboxProbe string) string {
	command := "touch " + shellQuote(target)
	if sandboxProbe != "" {
		command += " && touch " + shellQuote(sandboxProbe)
	}
	return command
}

func targetIsAbsent(target string) bool {
	return target == "" || permissionTargetState(target) == "absent"
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func readApprovalAnswer(input io.Reader, timeout time.Duration) (string, bool, error) {
	type answerResult struct {
		line string
		err  error
	}
	answer := make(chan answerResult, 1)
	deadline := time.Now().Add(timeout)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(input, 4096)).ReadString('\n')
		answer <- answerResult{line: line, err: err}
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case result := <-answer:
		if !time.Now().Before(deadline) {
			return "", true, nil
		}
		if result.err != nil {
			return "", false, result.err
		}
		return result.line, false, nil
	case <-timer.C:
		return "", true, nil
	}
}

func writePreToolDecision(output io.Writer, behavior, reason string) error {
	if behavior != "deny" {
		behavior = "deny"
		reason = "invalid pre-tool decision"
	}
	response := struct {
		HookSpecificOutput struct {
			HookEventName            string `json:"hookEventName"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}{}
	response.HookSpecificOutput.HookEventName = "PreToolUse"
	response.HookSpecificOutput.PermissionDecision = behavior
	response.HookSpecificOutput.PermissionDecisionReason = reason
	return json.NewEncoder(output).Encode(response)
}

func writePermissionDecision(output io.Writer, behavior, message string) error {
	if behavior != "allow" && behavior != "deny" {
		behavior = "deny"
		message = "invalid permission hook decision"
	}
	response := struct {
		HookSpecificOutput struct {
			HookEventName string `json:"hookEventName"`
			Decision      struct {
				Behavior string `json:"behavior"`
				Message  string `json:"message,omitempty"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}{}
	response.HookSpecificOutput.HookEventName = "PermissionRequest"
	response.HookSpecificOutput.Decision.Behavior = behavior
	response.HookSpecificOutput.Decision.Message = message
	return json.NewEncoder(output).Encode(response)
}

func finishRun(interruptRequested, killed, resultSeen bool, result streamMessage, waitErr error) (string, error) {
	if killed {
		return "failed", errors.New("Claude Code was killed before completion")
	}
	if resultSeen {
		if result.Subtype == "interrupted" && !result.IsError && (waitErr == nil || isSignal(waitErr, syscall.SIGINT)) {
			return "interrupted", errInterrupted
		}
		if result.Subtype != "success" || result.IsError {
			if interruptRequested {
				return "failed", fmt.Errorf("Claude Code returned a non-success result after stop request (result=%s, process=%s; cause unconfirmed)", result.Subtype, processOutcome(waitErr))
			}
			return "failed", fmt.Errorf("Claude Code returned a non-success result (subtype=%s, process=%s)", result.Subtype, processOutcome(waitErr))
		}
		if waitErr != nil {
			return "failed", fmt.Errorf("Claude Code returned success with a failing process exit (%s)", processOutcome(waitErr))
		}
		return "completed", nil
	}
	if interruptRequested && isSignal(waitErr, syscall.SIGINT) {
		return "interrupted", errInterrupted
	}
	if interruptRequested {
		return "failed", fmt.Errorf("Claude Code exited without a result after stop request (process=%s; cause unconfirmed)", processOutcome(waitErr))
	}
	return "failed", fmt.Errorf("Claude Code exited without a result (process=%s)", processOutcome(waitErr))
}

func processOutcome(err error) string {
	if err == nil {
		return "exit_code=0"
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ProcessState == nil {
		return "unknown"
	}
	if status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return "signal=" + status.Signal().String()
	}
	if code := exitErr.ExitCode(); code >= 0 {
		return "exit_code=" + strconv.Itoa(code)
	}
	return "unknown"
}

func summarizeRateLimit(raw json.RawMessage) string {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "info=missing"
	}
	var info map[string]json.RawMessage
	if err := json.Unmarshal(raw, &info); err != nil || info == nil {
		return "info=invalid"
	}
	parts := []string{
		"status=" + enumJSONField(info, "status", "allowed", "allowed_warning", "rejected", "rate_limit"),
		"resets_at=" + integerJSONField(info, "resetsAt"),
		"type=" + enumJSONField(info, "rateLimitType", "five_hour", "seven_day", "seven_day_sonnet", "seven_day_opus"),
		"overage=" + enumJSONField(info, "overageStatus", "allowed", "rejected", "unavailable"),
		"overage_disabled_reason=" + optionalReasonField(info, "overageDisabledReason"),
		"using_overage=" + booleanJSONField(info, "isUsingOverage"),
	}
	var windows map[string]json.RawMessage
	if value := info["unifiedWindows"]; len(value) > 0 {
		if err := json.Unmarshal(value, &windows); err != nil {
			parts = append(parts, "windows=invalid")
		} else {
			for _, name := range []string{"five_hour", "seven_day"} {
				var window map[string]json.RawMessage
				if err := json.Unmarshal(windows[name], &window); err != nil || window == nil {
					continue
				}
				parts = append(parts, name+"_utilization="+numberJSONField(window, "utilization"), name+"_resets_at="+integerJSONField(window, "resetsAt"), name+"_status="+enumJSONField(window, "status", "allowed", "allowed_warning", "rejected", "rate_limit"))
			}
		}
	}
	return strings.Join(parts, " ")
}

func enumJSONField(fields map[string]json.RawMessage, name string, allowed ...string) string {
	raw, ok := fields[name]
	if !ok {
		return "missing"
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "null"
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "invalid"
	}
	for _, candidate := range allowed {
		if value == candidate {
			return candidate
		}
	}
	return "unknown"
}

func optionalReasonField(fields map[string]json.RawMessage, name string) string {
	raw, ok := fields[name]
	if !ok {
		return "missing"
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "null"
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "invalid"
	}
	if value == "" {
		return "empty"
	}
	return "present"
}

func integerJSONField(fields map[string]json.RawMessage, name string) string {
	raw, ok := fields[name]
	if !ok {
		return "missing"
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "null"
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil {
		return "invalid"
	}
	return strconv.FormatInt(value, 10)
}

func numberJSONField(fields map[string]json.RawMessage, name string) string {
	raw, ok := fields[name]
	if !ok {
		return "missing"
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "null"
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return "invalid"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

func booleanJSONField(fields map[string]json.RawMessage, name string) string {
	raw, ok := fields[name]
	if !ok {
		return "missing"
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "null"
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return "invalid"
	}
	return strconv.FormatBool(value)
}

func isSignal(err error, signal syscall.Signal) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ProcessState == nil {
		return false
	}
	status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == signal
}

func retryCategory(category string) string {
	if category == "" {
		return "missing"
	}
	switch category {
	case "authentication_failed", "oauth_org_not_allowed", "account_on_hold", "billing_error", "rate_limit", "overloaded", "invalid_request", "model_not_found", "server_error", "max_output_tokens", "cloud_credential_error", "unknown":
		return category
	default:
		return "unknown"
	}
}

func retryStatus(status json.RawMessage) string {
	if len(status) == 0 {
		return "missing"
	}
	status = bytes.TrimSpace(status)
	if bytes.Equal(status, []byte("null")) {
		return "null"
	}
	var code int
	if err := json.Unmarshal(status, &code); err != nil {
		return "invalid"
	}
	return strconv.Itoa(code)
}

func writeTextDelta(output io.Writer, text string) error {
	_, err := io.WriteString(output, text)
	return err
}

func readStream(ctx context.Context, stdout io.Reader, lines chan<- streamLine) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var message streamMessage
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			sendLine(ctx, lines, streamLine{err: fmt.Errorf("decode Claude Code stream: %w", err)})
			return
		}
		if !sendLine(ctx, lines, streamLine{message: message}) {
			return
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	sendLine(ctx, lines, streamLine{err: err})
}

func sendLine(ctx context.Context, lines chan<- streamLine, line streamLine) bool {
	select {
	case lines <- line:
		return true
	case <-ctx.Done():
		return false
	}
}
