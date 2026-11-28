package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestReadStreamCapturesSessionAndResult(t *testing.T) {
	input := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"session-test"}`,
		`{"type":"result","subtype":"success","session_id":"session-test","result":"ok","is_error":false}`,
	}, "\n")
	lines := make(chan streamLine)
	done := make(chan struct{})
	go func() {
		defer close(done)
		readStream(context.Background(), strings.NewReader(input), lines)
	}()

	first := <-lines
	if first.err != nil {
		t.Fatalf("first line error = %v", first.err)
	}
	if first.message.SessionID != "session-test" || first.message.Subtype != "init" {
		t.Fatalf("first message = %#v", first.message)
	}
	second := <-lines
	if second.err != nil {
		t.Fatalf("second line error = %v", second.err)
	}
	if second.message.Type != "result" || second.message.Subtype != "success" || second.message.Result != "ok" || second.message.IsError {
		t.Fatalf("second message = %#v", second.message)
	}
	last := <-lines
	if !errors.Is(last.err, io.EOF) {
		t.Fatalf("terminal error = %v, want EOF", last.err)
	}
	<-done
}

func TestReadStreamReportsMalformedJSON(t *testing.T) {
	lines := make(chan streamLine)
	go readStream(context.Background(), strings.NewReader("not-json\n"), lines)
	line := <-lines
	var syntaxError *json.SyntaxError
	if !errors.As(line.err, &syntaxError) {
		t.Fatalf("stream error = %v, want JSON syntax error", line.err)
	}
}

func TestReadStreamCapturesRetryCategoryAndStatus(t *testing.T) {
	lines := make(chan streamLine)
	go readStream(context.Background(), strings.NewReader(`{"type":"system","subtype":"api_retry","error":"rate_limit","error_status":429}`), lines)
	line := <-lines
	if line.err != nil {
		t.Fatalf("line error = %v", line.err)
	}
	if retryCategory(line.message.Error) != "rate_limit" || retryStatus(line.message.ErrorStatus) != "429" {
		t.Fatalf("retry event = %#v", line.message)
	}
	if terminal := <-lines; !errors.Is(terminal.err, io.EOF) {
		t.Fatalf("terminal error = %v, want EOF", terminal.err)
	}
}

func TestReadStreamCapturesObservedRateLimitShapeWithoutLeakingUnknownValues(t *testing.T) {
	input := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1795867200,"rateLimitType":"five_hour","overageStatus":"allowed","overageDisabledReason":null,"isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1795867200,"status":"allowed"},"seven_day":{"utilization":0.21,"status":"allowed"}},"futureField":"ignored"}}`
	lines := make(chan streamLine)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		readStream(ctx, strings.NewReader(input), lines)
	}()
	line := <-lines
	if line.err != nil {
		t.Fatalf("line error = %v", line.err)
	}
	want := "status=allowed resets_at=1795867200 type=five_hour overage=allowed overage_disabled_reason=null using_overage=false five_hour_utilization=0.42 five_hour_resets_at=1795867200 five_hour_status=allowed seven_day_utilization=0.21 seven_day_resets_at=missing seven_day_status=allowed"
	if got := summarizeRateLimit(line.message.RateLimitInfo); got != want {
		t.Fatalf("rate limit summary = %q, want %q", got, want)
	}
	last := <-lines
	if !errors.Is(last.err, io.EOF) {
		t.Fatalf("terminal error = %v, want EOF", last.err)
	}
	<-done
}

func TestSummarizeRateLimitHandlesMissingAndUnknownShapes(t *testing.T) {
	for _, test := range []struct {
		name string
		data string
		want string
	}{
		{name: "missing", want: "info=missing"},
		{name: "null", data: `null`, want: "info=missing"},
		{name: "unexpected shape", data: `[]`, want: "info=invalid"},
		{name: "malformed JSON", data: `{`, want: "info=invalid"},
		{name: "unknown fields", data: `{"newField":"value","unifiedWindows":{"monthly":{"utilization":1}}}`, want: "status=missing resets_at=missing type=missing overage=missing overage_disabled_reason=missing using_overage=missing"},
		{name: "unknown enum is not echoed", data: `{"status":"attacker-controlled value"}`, want: "status=unknown resets_at=missing type=missing overage=missing overage_disabled_reason=missing using_overage=missing"},
		{name: "invalid field types", data: `{"status":{},"resetsAt":"1795867200","rateLimitType":42,"overageStatus":false,"overageDisabledReason":7,"isUsingOverage":"false","unifiedWindows":false}`, want: "status=invalid resets_at=invalid type=invalid overage=invalid overage_disabled_reason=invalid using_overage=invalid windows=invalid"},
		{name: "null and numeric types", data: `{"status":null,"resetsAt":null,"rateLimitType":null,"overageStatus":null,"overageDisabledReason":null,"isUsingOverage":null,"unifiedWindows":{"five_hour":{"utilization":"0.42","resetsAt":1.5,"status":"future"}}}`, want: "status=null resets_at=null type=null overage=null overage_disabled_reason=null using_overage=null five_hour_utilization=invalid five_hour_resets_at=invalid five_hour_status=unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := summarizeRateLimit(json.RawMessage(test.data)); got != test.want {
				t.Fatalf("summarizeRateLimit() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCommandArgsSelectSafeOrExplicitPermissionMode(t *testing.T) {
	defaultArgs, err := commandArgs("prompt", "", "", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !containsArg(defaultArgs, "--safe-mode") || !containsArg(defaultArgs, "--permission-prompts") || !containsArg(defaultArgs, "none") {
		t.Fatalf("default args do not retain safe deny mode: %v", defaultArgs)
	}
	permissionArgs, err := commandArgs("ignored-prompt", "", "", "/tmp/explicit-mcp.json", "mcp__permissions__approve", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"--restricted", "--strict-mcp-config", "/tmp/explicit-mcp.json", "--permission-prompt-tool", "mcp__permissions__approve", "host", "--input-format", "stream-json"} {
		if !containsArg(permissionArgs, expected) {
			t.Fatalf("permission args missing %q: %v", expected, permissionArgs)
		}
	}
	if containsArg(permissionArgs, "--safe-mode") || containsArg(permissionArgs, "none") || containsArg(permissionArgs, "prompt") {
		t.Fatalf("permission args unexpectedly disable MCP prompts: %v", permissionArgs)
	}
	if !containsArg(permissionArgs, "--input-format") {
		t.Fatalf("stream-json input format is missing: %v", permissionArgs)
	}
	if !containsArg(permissionArgs, "stream-json") {
		t.Fatalf("stream-json input mode is missing: %v", permissionArgs)
	}
	if _, err := commandArgs("prompt", "", "", "/tmp/explicit-mcp.json", "", false); err == nil {
		t.Fatal("incomplete permission MCP config unexpectedly accepted")
	}
	if _, err := commandArgs("prompt", "", "Bash(*)", "/tmp/explicit-mcp.json", "mcp__permissions__approve", false); err == nil {
		t.Fatal("allow rules unexpectedly bypassed permission verification")
	}
}

func TestConfigureStdinForwardsOnlyInStreamMode(t *testing.T) {
	input := bytes.NewBufferString(`{"type":"user"}`)
	command := exec.Command("fake-claude")
	configureStdin(command, true, input)
	if command.Stdin != input {
		t.Fatal("stream input was not forwarded to Claude Code")
	}
	configureStdin(command, false, input)
	if command.Stdin == input {
		t.Fatal("default mode unexpectedly forwards user stdin")
	}
}

func TestStreamInputPassesTwoTurnsThroughOneProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell fake CLI")
	}
	fakeCLI := filepath.Join(t.TempDir(), "fake-claude")
	script := `#!/bin/sh
while IFS= read -r message; do
  printf '%s\n' '{"type":"result","subtype":"success","result":"turn-complete","is_error":false}'
done
`
	if err := os.WriteFile(fakeCLI, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	args, err := commandArgs("unused", "", "", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(fakeCLI, args...)
	inputReader, inputWriter := io.Pipe()
	configureStdin(command, true, inputReader)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	for turn := 1; turn <= 2; turn++ {
		message := `{"type":"user","message":{"role":"user","content":"turn"},"parent_tool_use_id":null}` + "\n"
		if _, err := io.WriteString(inputWriter, message); err != nil {
			t.Fatal(err)
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("turn %d result read: %v", turn, err)
		}
		var result streamMessage
		if err := json.Unmarshal([]byte(line), &result); err != nil || result.Type != "result" || result.Subtype != "success" {
			t.Fatalf("turn %d result = %q (%v)", turn, line, err)
		}
	}
	if err := inputWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("fake CLI wait: %v", err)
	}
}

func containsArg(args []string, expected string) bool {
	for _, arg := range args {
		if arg == expected {
			return true
		}
	}
	return false
}

func TestReadStreamKeepsEveryResultAndUsesFinalResult(t *testing.T) {
	for _, test := range []struct {
		name      string
		payloads  []string
		wantState string
	}{
		{
			name: "later success follows earlier error",
			payloads: []string{
				`{"type":"result","subtype":"error_during_execution","is_error":true}`,
				`{"type":"result","subtype":"success","is_error":false}`,
			},
			wantState: "completed",
		},
		{
			name: "later background failure follows earlier success",
			payloads: []string{
				`{"type":"result","subtype":"success","is_error":false}`,
				`{"type":"result","subtype":"error_during_execution","is_error":true}`,
			},
			wantState: "failed",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := strings.Join(test.payloads, "\n")
			lines := make(chan streamLine)
			go readStream(context.Background(), strings.NewReader(input), lines)
			var results []streamMessage
			for {
				line := <-lines
				if line.err != nil {
					if !errors.Is(line.err, io.EOF) {
						t.Fatalf("stream error = %v", line.err)
					}
					break
				}
				if line.message.Type == "result" {
					results = append(results, line.message)
				}
			}
			if len(results) != 2 {
				t.Fatalf("result count = %d, want 2", len(results))
			}
			state, _ := finishRun(false, false, true, results[len(results)-1], nil)
			if state != test.wantState {
				t.Fatalf("final result classification = %q, want %q", state, test.wantState)
			}
		})
	}

	args, err := commandArgs("must-not-be-positional", "", "", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if containsArg(args, "must-not-be-positional") || !containsArg(args, "--input-format") || !containsArg(args, "stream-json") {
		t.Fatalf("stream input args = %v", args)
	}
}

func TestReadStreamCapturesTextDeltaVerbatim(t *testing.T) {
	input := `{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"  first  second\n"}}}`
	lines := make(chan streamLine)
	go readStream(context.Background(), strings.NewReader(input), lines)
	line := <-lines
	if line.err != nil {
		t.Fatalf("line error = %v", line.err)
	}
	if line.message.Type != "stream_event" || line.message.Event.Delta.Type != "text_delta" || line.message.Event.Delta.Text != "  first  second\n" {
		t.Fatalf("stream event = %#v", line.message)
	}
	if terminal := <-lines; !errors.Is(terminal.err, io.EOF) {
		t.Fatalf("terminal error = %v, want EOF", terminal.err)
	}
}

func TestReadStreamDistinguishesMissingAndNullRetryStatus(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload string
		want    string
	}{
		{name: "missing", payload: `{"type":"system","subtype":"api_retry"}`, want: "missing"},
		{name: "no response", payload: `{"type":"system","subtype":"api_retry","error_status":null}`, want: "null"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var message streamMessage
			if err := json.Unmarshal([]byte(test.payload), &message); err != nil {
				t.Fatal(err)
			}
			if got := retryStatus(message.ErrorStatus); got != test.want {
				t.Fatalf("retryStatus() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRetryCategorySanitizesUnknownAndMissingValues(t *testing.T) {
	if got := retryCategory(""); got != "missing" {
		t.Fatalf("missing category = %q", got)
	}
	if got := retryCategory("unexpected detail"); got != "unknown" {
		t.Fatalf("unknown category = %q", got)
	}
}

func TestWriteTextDeltaPreservesWhitespace(t *testing.T) {
	var output bytes.Buffer
	text := " first  second\nthird "
	if err := writeTextDelta(&output, text); err != nil {
		t.Fatal(err)
	}
	if output.String() != text {
		t.Fatalf("delta output = %q, want %q", output.String(), text)
	}
}

func TestFinishRunClassifiesTerminalOutcomes(t *testing.T) {
	for _, test := range []struct {
		name          string
		interrupted   bool
		killed        bool
		resultSeen    bool
		result        streamMessage
		waitErr       error
		wantState     string
		wantError     bool
		wantInterrupt bool
	}{
		{name: "success", resultSeen: true, result: streamMessage{Subtype: "success"}, wantState: "completed"},
		{name: "killed before completion", killed: true, resultSeen: true, result: streamMessage{Subtype: "success"}, waitErr: errors.New("killed"), wantState: "failed", wantError: true},
		{name: "failed result", resultSeen: true, result: streamMessage{Subtype: "error_during_execution", IsError: true}, wantState: "failed", wantError: true},
		{name: "missing result", wantState: "failed", wantError: true},
		{name: "success with bad exit", resultSeen: true, result: streamMessage{Subtype: "success"}, waitErr: errors.New("nonzero exit"), wantState: "failed", wantError: true},
		{name: "interrupt without result", interrupted: true, wantState: "failed", wantError: true},
		{name: "failure after interrupt", interrupted: true, waitErr: errors.New("signal delivery failed"), wantState: "failed", wantError: true},
		{name: "generic failed result after interrupt", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "error_max_turns", IsError: true}, waitErr: processExitError(t, 1), wantState: "failed", wantError: true},
		{name: "execution error after SIGINT request is unconfirmed failure", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "error_during_execution", IsError: true}, waitErr: processExitError(t, 1), wantState: "failed", wantError: true},
		{name: "generic result after SIGINT request", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "error_max_turns", IsError: true}, waitErr: errors.New("exit 1"), wantState: "failed", wantError: true},
		{name: "cancelled result without SIGINT request", resultSeen: true, result: streamMessage{Subtype: "error_during_execution", IsError: true}, waitErr: processExitError(t, 1), wantState: "failed", wantError: true},
		{name: "completed during interrupt", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "success"}, wantState: "completed"},
		{name: "exit 130 without explicit interrupted evidence", interrupted: true, waitErr: processExitError(t, 130), wantState: "failed", wantError: true},
		{name: "direct SIGINT does not overwrite conflicting failure result", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "error_max_turns", IsError: true}, waitErr: processExitError(t, 130), wantState: "failed", wantError: true},
		{name: "explicit interrupted result", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "interrupted"}, wantState: "interrupted", wantError: true, wantInterrupt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, err := finishRun(test.interrupted, test.killed, test.resultSeen, test.result, test.waitErr)
			if state != test.wantState || (err != nil) != test.wantError || errors.Is(err, errInterrupted) != test.wantInterrupt {
				t.Fatalf("finishRun() = (%q, %v), want (%q, wantError=%t, wantInterrupt=%t)", state, err, test.wantState, test.wantError, test.wantInterrupt)
			}
		})
	}

}

func processExitError(t *testing.T, code int) error {
	t.Helper()
	command := exec.Command("sh", "-c", "exit "+strconv.Itoa(code))
	if err := command.Run(); err != nil {
		return err
	}
	t.Fatalf("command unexpectedly exited with code 0; wanted %d", code)
	return nil
}

func TestFinishRunClassifiesDirectSIGINTSignal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("verifies Linux process signal status")
	}
	waitErr := runFakeCLIUntilSignal(t, os.Interrupt)
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != -1 {
		t.Fatalf("fake CLI wait error = %v, want direct signal exit code -1", waitErr)
	}
	state, err := finishRun(true, false, false, streamMessage{}, waitErr)
	if state != "interrupted" || !errors.Is(err, errInterrupted) {
		t.Fatalf("finishRun(SIGINT) = (%q, %v), want interrupted", state, err)
	}

	state, err = finishRun(true, false, true, streamMessage{Subtype: "error_max_turns", IsError: true}, waitErr)
	if state != "failed" || err == nil || errors.Is(err, errInterrupted) {
		t.Fatalf("finishRun(failure result, SIGINT) = (%q, %v), want failed", state, err)
	}
}

func TestFinishRunRejectsUnrelatedSignalAfterSIGINTRequest(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("verifies Linux process signal status")
	}
	waitErr := runFakeCLIUntilSignal(t, syscall.SIGTERM)
	state, err := finishRun(true, false, false, streamMessage{}, waitErr)
	if state != "failed" || err == nil || errors.Is(err, errInterrupted) {
		t.Fatalf("finishRun(SIGTERM) = (%q, %v), want failed", state, err)
	}
}

func runFakeCLIUntilSignal(t *testing.T, signal os.Signal) error {
	t.Helper()
	fakeCLI := filepath.Join(t.TempDir(), "fake-claude")
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sleep, fakeCLI); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(fakeCLI, "30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if err := command.Process.Signal(signal); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatal(err)
	}
	return command.Wait()
}
