// Command claude-code runs the installed Claude Code CLI as a small verification client.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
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
	permissionMCPConfig := flag.String("permission-mcp-config", "", "explicit MCP config for opt-in permission prompt verification")
	permissionPromptTool := flag.String("permission-prompt-tool", "", "full MCP tool name for opt-in permission prompt verification")
	streamInput := flag.Bool("stream-input", false, "read user messages from stdin as stream-json")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall operation timeout")
	interruptAfter := flag.Duration("interrupt-after", 0, "send SIGINT after this delay")
	killAfter := flag.Duration("kill-after", 0, "kill the CLI after this delay (abnormal-exit verification)")
	flag.Parse()
	args, err := commandArgs(*prompt, *resumeID, *allowedTools, *permissionMCPConfig, *permissionPromptTool, *streamInput)
	if err != nil {
		return err
	}
	if *interruptAfter > 0 && *killAfter > 0 {
		return errors.New("-interrupt-after and -kill-after cannot be combined")
	}

	ctx, timeoutCancel := context.WithTimeout(context.Background(), *timeout)
	defer timeoutCancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	cmd := exec.CommandContext(ctx, *cli, args...)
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

func commandArgs(prompt, resumeID, allowedTools, permissionMCPConfig, permissionPromptTool string, streamInput bool) ([]string, error) {
	args := []string{"--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-mode", "dontAsk", "--permission-prompts", "none"}
	if !streamInput {
		args = append(args, prompt)
	}
	if (permissionMCPConfig == "") != (permissionPromptTool == "") {
		return nil, errors.New("-permission-mcp-config and -permission-prompt-tool must be used together")
	}
	if permissionMCPConfig != "" && allowedTools != "" {
		return nil, errors.New("-allowed-tools cannot be combined with permission prompt verification")
	}
	if permissionMCPConfig == "" {
		args = append([]string{"--safe-mode"}, args...)
	} else {
		// Restricted mode skips user/project/local settings; strict MCP mode loads only this explicit host.
		args = []string{"--restricted", "--strict-mcp-config", "--mcp-config", permissionMCPConfig, "--tools", "Bash,Read", "--permission-mode", "default", "--permission-prompt-tool", permissionPromptTool, "--permission-prompts", "host", "--print", "--output-format", "stream-json", "--verbose", "--include-partial-messages"}
		if !streamInput {
			args = append(args, prompt)
		}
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
