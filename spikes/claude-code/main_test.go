package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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

func TestCommandArgsSelectSafeDenyMode(t *testing.T) {
	defaultArgs, err := commandArgs("prompt", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !containsArg(defaultArgs, "--safe-mode") || !containsArg(defaultArgs, "--permission-prompts") || !containsArg(defaultArgs, "none") {
		t.Fatalf("default args do not retain safe deny mode: %v", defaultArgs)
	}
	streamArgs, err := commandArgs("must-not-be-positional", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if containsArg(streamArgs, "must-not-be-positional") || !containsArg(streamArgs, "--input-format") || !containsArg(streamArgs, "stream-json") {
		t.Fatalf("stream input args = %v", streamArgs)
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

func TestPermissionHookAcceptsOnlyExactTemporaryTouchRequest(t *testing.T) {
	target := filepath.Join(os.TempDir(), "ordior-permission-test's", "approved.txt")
	command := "touch " + shellQuote(target)
	commandJSON, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	valid := `{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":` + string(commandJSON) + `}}`
	request, err := parsePermissionRequest([]byte(valid), target)
	if err != nil || request.ToolInput.Command != command {
		t.Fatalf("parsePermissionRequest() = (%#v, %v), want exact test request", request, err)
	}
	for _, test := range []struct {
		name   string
		input  string
		target string
	}{
		{name: "wrong event", input: strings.Replace(valid, "PermissionRequest", "PreToolUse", 1), target: target},
		{name: "wrong tool", input: strings.Replace(valid, `"Bash"`, `"Write"`, 1), target: target},
		{name: "extra command", input: strings.Replace(valid, commandJSONString(t, command), commandJSONString(t, command+" && whoami"), 1), target: target},
		{name: "different target", input: valid, target: filepath.Join(os.TempDir(), "ordior-permission-other", "approved.txt")},
		{name: "malformed input", input: `{`, target: target},
		{name: "outside temporary test directory", input: valid, target: filepath.Join(t.TempDir(), "approved.txt")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parsePermissionRequest([]byte(test.input), test.target); err == nil {
				t.Fatal("untrusted permission request was accepted")
			}
		})
	}
}

func commandJSONString(t *testing.T, command string) string {
	t.Helper()
	encoded, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestPermissionHookDecisionOutputIsOneTimeAllowOrDeny(t *testing.T) {
	for _, behavior := range []string{"allow", "deny"} {
		t.Run(behavior, func(t *testing.T) {
			var output bytes.Buffer
			if err := writePermissionDecision(&output, behavior, "test response"); err != nil {
				t.Fatal(err)
			}
			var response struct {
				HookSpecificOutput struct {
					HookEventName string `json:"hookEventName"`
					Decision      struct {
						Behavior string `json:"behavior"`
						Message  string `json:"message"`
					} `json:"decision"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.HookSpecificOutput.HookEventName != "PermissionRequest" || response.HookSpecificOutput.Decision.Behavior != behavior {
				t.Fatalf("permission response = %s", output.String())
			}
		})
	}
	var output bytes.Buffer
	if err := writePermissionDecision(&output, "unexpected", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"behavior":"deny"`) {
		t.Fatalf("invalid behavior did not fail closed: %s", output.String())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestPermissionResponseWriteFailureIsObservable(t *testing.T) {
	if err := writePermissionExchange(failingWriter{}, permissionExchange{ID: "request", Decision: "allow"}); err == nil {
		t.Fatal("failed socket response write was reported as successful")
	}
}

func TestPermissionHookAnswerAndTimeoutFailClosed(t *testing.T) {
	for _, test := range []struct {
		name     string
		input    string
		timeout  time.Duration
		wantText string
		wantWait bool
	}{
		{name: "allow", input: "y\n", timeout: time.Second, wantText: "y\n"},
		{name: "deny", input: "n\n", timeout: time.Second, wantText: "n\n"},
		{name: "unexpected input", input: "always\n", timeout: time.Second, wantText: "always\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			answer, timedOut, err := readApprovalAnswer(strings.NewReader(test.input), test.timeout)
			if answer != test.wantText || timedOut != test.wantWait || err != nil {
				t.Fatalf("readApprovalAnswer() = (%q, %t, %v)", answer, timedOut, err)
			}
		})
	}
	for _, test := range []struct {
		name  string
		input string
	}{
		{name: "partial allow at EOF", input: "y"},
		{name: "empty EOF"},
	} {
		t.Run(test.name, func(t *testing.T) {
			answer, timedOut, err := readApprovalAnswer(strings.NewReader(test.input), time.Second)
			if answer != "" || timedOut || !errors.Is(err, io.EOF) {
				t.Fatalf("incomplete answer = (%q, %t, %v), want EOF denial", answer, timedOut, err)
			}
			if behavior, _ := permissionAnswerDecision(answer, timedOut, err); behavior != "deny" {
				t.Fatalf("incomplete answer decision = %q, want deny", behavior)
			}
		})
	}
	answer, timedOut, err := readApprovalAnswer(errorReader{}, time.Second)
	if answer != "" || timedOut || err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("read failure = (%q, %t, %v), want a non-EOF error", answer, timedOut, err)
	}
	answer, timedOut, err = readApprovalAnswer(partialErrorReader{}, time.Second)
	behavior, reason := permissionAnswerDecision(answer, timedOut, err)
	if answer != "" || timedOut || err == nil || behavior != "deny" || reason != "incomplete" {
		t.Fatalf("partial read failure = (%q, %t, %v), want deny", answer, timedOut, err)
	}
	reader, writer := io.Pipe()
	answer, timedOut, err = readApprovalAnswer(reader, time.Millisecond)
	_ = reader.Close()
	_ = writer.Close()
	if answer != "" || !timedOut || err != nil {
		t.Fatalf("no response = (%q, %t, %v), want timeout", answer, timedOut, err)
	}
	if behavior, reason := permissionAnswerDecision(answer, timedOut, err); behavior != "deny" || reason != "timeout" {
		t.Fatalf("no response decision = (%q, %q), want deny/timeout", behavior, reason)
	}
	answer, timedOut, err = readApprovalAnswer(delayedAnswerReader{answer: "y\n", delay: 20 * time.Millisecond}, time.Millisecond)
	if answer != "" || !timedOut || err != nil {
		t.Fatalf("late answer = (%q, %t, %v), want timeout denial", answer, timedOut, err)
	}
	for _, test := range []struct {
		answer string
		want   string
	}{
		{answer: "y\n", want: "allow"},
		{answer: "Y\n", want: "allow"},
		{answer: "n\n", want: "deny"},
		{answer: "always\n", want: "deny"},
		{answer: "y", want: "deny"},
	} {
		if got, _ := permissionAnswerDecision(test.answer, false, nil); got != test.want {
			t.Errorf("permissionAnswerDecision(%q) = %q, want %q", test.answer, got, test.want)
		}
	}
}

func TestPermissionSocketReturnsOnlyCorrelatedExplicitDecisions(t *testing.T) {
	for _, test := range []struct{ answer, want string }{{"y\n", "allow"}, {"n\n", "deny"}, {"yes\n", "deny"}} {
		t.Run(test.want+"/"+strings.TrimSpace(test.answer), func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", "ordior-permission-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(tempDir) })
			target := filepath.Join(tempDir, "approved.txt")
			listener, err := net.Listen("unix", filepath.Join(tempDir, "approval.sock"))
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				servePermissionRequests(listener, target, strings.NewReader(test.answer), time.Second)
			}()
			request := permissionRequest{}
			request.ToolInput.Command = "touch " + shellQuote(target)
			got, _ := exchangePermissionRequest(listener.Addr().String(), request, time.Second)
			_ = listener.Close()
			<-done
			if got != test.want {
				t.Fatalf("socket decision = %q, want %q", got, test.want)
			}
			if got == "allow" && permissionTargetState(target) != "absent" {
				t.Fatal("approval changed target before the tool ran")
			}
		})
	}
}

func TestPermissionHookSubprocessCompletesParentSocketApproval(t *testing.T) {
	for _, sandboxed := range []bool{false, true} {
		name := "regular"
		if sandboxed {
			name = "inner sandbox"
		}
		t.Run(name, func(t *testing.T) {
			if os.Getenv("ORDIOR_PERMISSION_HOOK_CHILD") == "1" {
				args := []string{"-approval-target", os.Getenv("ORDIOR_PERMISSION_TARGET"), "-approval-socket", os.Getenv("ORDIOR_PERMISSION_SOCKET"), "-approval-timeout", "1s"}
				if probe := os.Getenv("ORDIOR_PERMISSION_PROBE"); probe != "" {
					args = append(args, "-sandbox-deny-target", probe)
				}
				if err := runPermissionHook(args); err != nil {
					fmt.Fprintln(os.Stderr, err)
					os.Exit(2)
				}
				os.Exit(0)
			}

			root, err := os.MkdirTemp("", "ordior-permission-socket-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(root) })
			workspace := root
			probe := ""
			if sandboxed {
				workspace = filepath.Join(root, "workspace")
				if err := os.Mkdir(workspace, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(root, "outside"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(workspace, "approved.txt")
			if sandboxed {
				probe = permissionSandboxProbePath(target)
			}
			socketPath := filepath.Join(root, "approval.sock")
			listener, err := net.Listen("unix", socketPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(socketPath, 0o600); err != nil {
				_ = listener.Close()
				t.Fatal(err)
			}
			request, err := json.Marshal(map[string]any{
				"hook_event_name": "PermissionRequest",
				"tool_name":       "Bash",
				"tool_input":      map[string]string{"command": permissionTestCommand(target, probe)},
			})
			if err != nil {
				t.Fatal(err)
			}
			command := exec.Command(os.Args[0], "-test.run=^TestPermissionHookSubprocessCompletesParentSocketApproval$")
			command.Env = append(os.Environ(), "ORDIOR_PERMISSION_HOOK_CHILD=1", "ORDIOR_PERMISSION_TARGET="+target, "ORDIOR_PERMISSION_SOCKET="+socketPath, "ORDIOR_PERMISSION_PROBE="+probe)
			command.Stdin = bytes.NewReader(request)
			var stdout bytes.Buffer
			command.Stdout = &stdout
			var stderr bytes.Buffer
			command.Stderr = &stderr
			serverDone := make(chan struct{})
			go func() {
				defer close(serverDone)
				servePermissionRequestsForMode(listener, target, probe, strings.NewReader("y\n"), time.Second)
			}()
			if err := command.Run(); err != nil {
				_ = listener.Close()
				<-serverDone
				t.Fatalf("permission hook subprocess failed: %v; stderr=%s", err, stderr.String())
			}
			<-serverDone
			if !strings.Contains(stdout.String(), `"behavior":"allow"`) {
				t.Fatalf("hook response = %q; want explicit allow", stdout.String())
			}
			if permissionTargetState(target) != "absent" {
				t.Fatalf("hook process created the target before tool execution: %s", permissionTargetState(target))
			}
		})
	}
}

func TestReadPermissionMessageRequiresOneCompleteBoundedFrame(t *testing.T) {
	valid, err := json.Marshal(permissionExchange{ID: "0123456789abcdef0123456789abcdef", Decision: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	unknownFields, err := json.Marshal(map[string]any{"id": "0123456789abcdef0123456789abcdef", "decision": "allow", "future": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		frame []byte
		want  bool
	}{
		{name: "complete line", frame: append(append([]byte(nil), valid...), '\n'), want: true},
		{name: "unknown fields ignored", frame: append(unknownFields, '\n'), want: true},
		{name: "missing newline", frame: valid},
		{name: "invalid suffix", frame: append(append([]byte(nil), valid...), []byte("!\n")...)},
		{name: "extra line", frame: append(append(append([]byte(nil), valid...), '\n'), []byte("{}\n")...)},
		{name: "over limit", frame: append(bytes.Repeat([]byte{' '}, permissionMessageLimit), '\n')},
	} {
		t.Run(test.name, func(t *testing.T) {
			var message permissionExchange
			err := readPermissionMessage(bytes.NewReader(test.frame), &message)
			if (err == nil) != test.want {
				t.Fatalf("readPermissionMessage() error = %v, want success=%t", err, test.want)
			}
		})
	}
}

func TestPermissionSocketDeniesMalformedRequestsWithoutUsingInput(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "ordior-permission-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)
	target := filepath.Join(tempDir, "approved.txt")
	valid, err := json.Marshal(permissionExchange{ID: "0123456789abcdef0123456789abcdef", Command: "touch " + shellQuote(target)})
	if err != nil {
		t.Fatal(err)
	}
	frames := [][]byte{
		valid,
		append(append([]byte(nil), valid...), []byte("!\n")...),
		append(append([]byte(nil), valid...), '\n', '{', '}', '\n'),
		append(bytes.Repeat([]byte{' '}, permissionMessageLimit), '\n'),
	}
	for _, responseOnly := range []permissionExchange{
		{ID: "0123456789abcdef0123456789abcdef", Command: "touch " + shellQuote(target), Decision: "allow"},
		{ID: "0123456789abcdef0123456789abcdef", Command: "touch " + shellQuote(target), Message: "unexpected"},
	} {
		frame, err := json.Marshal(responseOnly)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, append(frame, '\n'))
	}
	for i, frame := range frames {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			listener, err := net.Listen("unix", filepath.Join(tempDir, "approval.sock"))
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				servePermissionRequests(listener, target, strings.NewReader("y\n"), time.Second)
			}()
			conn, err := net.Dial("unix", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write(frame); err != nil {
				t.Fatal(err)
			}
			if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
			var response permissionExchange
			err = readPermissionMessage(conn, &response)
			_ = conn.Close()
			<-done
			_ = os.Remove(filepath.Join(tempDir, "approval.sock"))
			if err != nil || response.Decision != "deny" || permissionTargetState(target) != "absent" {
				t.Fatalf("malformed request response = %#v, err=%v, target=%s", response, err, permissionTargetState(target))
			}
		})
	}
}

func TestPermissionSocketRejectsMismatchedAndDisconnectedResponses(t *testing.T) {
	for _, test := range []string{"mismatched id", "disconnect", "missing newline", "invalid suffix", "over limit"} {
		t.Run(test, func(t *testing.T) {
			listener, err := net.Listen("unix", filepath.Join(t.TempDir(), "response.sock"))
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				var request permissionExchange
				if json.NewDecoder(conn).Decode(&request) != nil || test == "disconnect" {
					return
				}
				response := permissionExchange{ID: request.ID, Decision: "allow"}
				if test == "mismatched id" {
					response.ID += "00"
				}
				payload, _ := json.Marshal(response)
				switch test {
				case "missing newline":
				case "invalid suffix":
					payload = append(payload, []byte("!\n")...)
				case "over limit":
					payload = append(bytes.Repeat([]byte{' '}, permissionMessageLimit), '\n')
				default:
					payload = append(payload, '\n')
				}
				_, _ = conn.Write(payload)
			}()
			request := permissionRequest{}
			decision, _ := exchangePermissionRequest(listener.Addr().String(), request, time.Second)
			if decision != "deny" {
				t.Fatalf("invalid transport decision = %q, want deny", decision)
			}
		})
	}
}

func TestPermissionSocketClosesAfterOneDecision(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "ordior-permission-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)
	target := filepath.Join(tempDir, "approved.txt")
	listener, err := net.Listen("unix", filepath.Join(tempDir, "approval.sock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		servePermissionRequests(listener, target, strings.NewReader("y\n"), time.Second)
	}()
	socketPath := listener.Addr().String()
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	request := permissionExchange{ID: "0123456789abcdef0123456789abcdef", Command: "touch " + shellQuote(target)}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	var response permissionExchange
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if response.ID != request.ID || response.Decision != "allow" {
		t.Fatalf("initial request response = %#v, want correlated allow", response)
	}
	<-done
	if replay, err := net.Dial("unix", socketPath); err == nil {
		_ = replay.Close()
		t.Fatal("duplicate request connected after the one-time response")
	}
}

func TestPermissionSocketTimeoutClosesApprovalRoute(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "ordior-permission-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)
	target := filepath.Join(tempDir, "approved.txt")
	listener, err := net.Listen("unix", filepath.Join(tempDir, "approval.sock"))
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); servePermissionRequests(listener, target, reader, 20*time.Millisecond) }()
	request := permissionRequest{}
	request.ToolInput.Command = "touch " + shellQuote(target)
	decision, _ := exchangePermissionRequest(listener.Addr().String(), request, 20*time.Millisecond)
	_ = writer.Close()
	_ = reader.Close()
	<-done
	if decision != "deny" || permissionTargetState(target) != "absent" {
		t.Fatalf("timeout = %q, target=%s; want deny and absent", decision, permissionTargetState(target))
	}
	if decision, _ := exchangePermissionRequest(listener.Addr().String(), request, 20*time.Millisecond); decision != "deny" {
		t.Fatalf("timed-out route accepted a later answer: %q", decision)
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

type partialErrorReader struct{}

func (partialErrorReader) Read(output []byte) (int, error) {
	return copy(output, "y"), errors.New("disconnected")
}

type delayedAnswerReader struct {
	answer string
	delay  time.Duration
}

func (reader delayedAnswerReader) Read(output []byte) (int, error) {
	time.Sleep(reader.delay)
	return copy(output, reader.answer), nil
}

func TestPreToolGuardAllowsOnlyExactTemporaryTouch(t *testing.T) {
	target := filepath.Join(os.TempDir(), "ordior-permission-test", "approved.txt")
	valid := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":` + commandJSONString(t, "touch "+shellQuote(target)) + `}}`
	if _, err := parseToolRequest([]byte(valid), target, "PreToolUse"); err != nil {
		t.Fatalf("exact pre-tool request rejected: %v", err)
	}
	for _, input := range []string{
		strings.Replace(valid, "PreToolUse", "PermissionRequest", 1),
		strings.Replace(valid, commandJSONString(t, "touch "+shellQuote(target)), commandJSONString(t, "touch "+shellQuote(target)+"; id"), 1),
		strings.Replace(valid, `"Bash"`, `"Read"`, 1),
		strings.Replace(valid, `"tool_input":{`, `"tool_input":{"dangerouslyDisableSandbox":true,`, 1),
		`{`,
	} {
		var output bytes.Buffer
		if _, err := parseToolRequest([]byte(input), target, "PreToolUse"); err == nil {
			t.Fatalf("unexpected pre-tool request accepted: %s", input)
		}
		if err := writePreToolDecision(&output, "deny", "blocked"); err != nil || !strings.Contains(output.String(), `"permissionDecision":"deny"`) {
			t.Fatalf("pre-tool deny response = %q (%v)", output.String(), err)
		}
	}
}

func TestPermissionTargetStateIsCheckedBeforeAndAfterApproval(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "ordior-permission-review-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tempDir) })
	target := filepath.Join(tempDir, "approved.txt")
	if permissionTargetState(target) != "absent" {
		t.Fatalf("initial target state = %q, want absent", permissionTargetState(target))
	}
	if err := requireAbsentTarget(target); err != nil {
		t.Fatalf("absent target rejected: %v", err)
	}
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if permissionTargetState(target) != "created" {
		t.Fatalf("final target state = %q, want created", permissionTargetState(target))
	}
	if err := requireAbsentTarget(target); err == nil {
		t.Fatal("existing target passed the pre-approval absence check")
	}
}

func TestPermissionInnerSandboxAuditRequiresObservedApprovalAndSandboxEvidence(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "workspace", "approved.txt")
	probe := filepath.Join(root, "outside", "blocked.txt")
	marker := filepath.Join(root, "workspace", ".probe-result.json")
	if err := os.Mkdir(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Dir(probe), 0o700); err != nil {
		t.Fatal(err)
	}

	newAudit := func(outcome permissionHookOutcome) permissionTestAudit {
		outcomes := make(chan permissionHookOutcome, 1)
		outcomes <- outcome
		return permissionTestAudit{
			outcomes: outcomes, expectedOutcome: outcome.State, target: target, sandboxProbe: probe, probeResult: marker,
			probeResultState: "absent", parentNetNS: "net:[outer]",
			processCompleted: true, resultSeen: true,
			result: streamMessage{Subtype: "success"}, terminal: "completed",
		}
	}
	t.Run("actual approval must match requested trial", func(t *testing.T) {
		audit := newAudit(permissionHookOutcome{State: "human_deny", Decision: "deny", ResponseSent: true})
		audit.expectedOutcome = "allow"
		if err := validatePermissionTestAudit(audit, "absent", "absent", nil); err == nil {
			t.Fatal("wrong human decision was accepted as the allow trial")
		}
	})

	t.Run("allow requires target and denied outside probe", func(t *testing.T) {
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(permissionSandboxProbeResult{WorkWrite: "created", OutsideWrite: "denied", OutsideErrno: syscall.EACCES.Error(), NetNS: "net:[test]"})
		if err != nil {
			t.Fatal(err)
		}
		audit := newAudit(permissionHookOutcome{State: "allow", Decision: "allow", ResponseSent: true})
		audit.probeResultState = "created"
		audit.probeResultData = data
		if err := validatePermissionTestAudit(audit, "created", "absent", nil); err != nil {
			t.Fatalf("valid allow evidence rejected: %v", err)
		}
		_ = os.Remove(target)
		data, err = json.Marshal(permissionSandboxProbeResult{WorkWrite: "created", OutsideWrite: "denied", OutsideErrno: syscall.EROFS.Error(), NetNS: "net:[test]"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		audit = newAudit(permissionHookOutcome{State: "allow", Decision: "allow", ResponseSent: true})
		audit.probeResultState = "created"
		audit.probeResultData = data
		if err := validatePermissionTestAudit(audit, "created", "absent", nil); err != nil {
			t.Fatalf("read-only filesystem denial was rejected: %v", err)
		}
		_ = os.Remove(target)
	})

	for _, test := range []struct {
		name       string
		outcome    permissionHookOutcome
		target     string
		probe      string
		result     streamMessage
		cleanupErr error
	}{
		{name: "hook not reached", outcome: permissionHookOutcome{State: "not_reached", ResponseSent: false}},
		{name: "timeout leaves files absent", outcome: permissionHookOutcome{State: "timeout", Decision: "deny", ResponseSent: true}, result: streamMessage{Subtype: "success", PermissionDenials: []json.RawMessage{json.RawMessage(`{}`)}}},
		{name: "denied target unexpectedly created", outcome: permissionHookOutcome{State: "human_deny", Decision: "deny", ResponseSent: true}, target: "created", result: streamMessage{Subtype: "success", PermissionDenials: []json.RawMessage{json.RawMessage(`{}`)}}},
		{name: "allow outside file unexpectedly created", outcome: permissionHookOutcome{State: "allow", Decision: "allow", ResponseSent: true}, target: "created", probe: "created"},
		{name: "cleanup failed", outcome: permissionHookOutcome{State: "human_deny", Decision: "deny", ResponseSent: true}, cleanupErr: errors.New("remove failed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.target == "created" {
				if err := os.WriteFile(target, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(target)
			}
			if test.probe == "created" {
				if err := os.WriteFile(probe, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(probe)
			}
			audit := newAudit(test.outcome)
			if test.probe == "created" {
				audit.probeResultState = "created"
			}
			if test.result.Subtype != "" {
				audit.result = test.result
			}
			if err := validatePermissionTestAudit(audit, test.target, test.probe, test.cleanupErr); err == nil {
				t.Fatal("invalid permission test evidence was accepted")
			}
		})
	}
}

func TestRateLimitRejectionBlocksPermissionTest(t *testing.T) {
	for _, test := range []struct {
		info string
		want bool
	}{{`{"status":"rejected"}`, true}, {`{"status":"rate_limit"}`, true}, {`{"status":"allowed"}`, false}, {`{`, false}} {
		if got := rateLimitRejected(json.RawMessage(test.info)); got != test.want {
			t.Errorf("rateLimitRejected(%s) = %t, want %t", test.info, got, test.want)
		}
	}
}

func TestPermissionHookTestBuildsOnlyEphemeralRestrictedSettings(t *testing.T) {
	args, target, cleanup, _, err := permissionHookTestArgs(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	settingsPath := ""
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--settings" {
			settingsPath = args[i+1]
		}
	}
	if settingsPath == "" || !validPermissionTarget(target) {
		cleanup()
		t.Fatalf("temporary settings/target missing: %v, %q", args, target)
	}
	tempDir := filepath.Dir(target)
	for path, want := range map[string]os.FileMode{tempDir: 0o700, filepath.Join(tempDir, "approval.sock"): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			cleanup()
			t.Fatalf("stat temporary permission path %q: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			cleanup()
			t.Fatalf("temporary permission path %q mode = %v, want %v", path, got, want)
		}
	}
	settingsBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		cleanup()
		t.Fatal(err)
	}
	var settings permissionHookSettings
	if err := json.Unmarshal(settingsBytes, &settings); err != nil {
		cleanup()
		t.Fatal(err)
	}
	if settings.Sandbox != nil {
		t.Fatal("standalone hook mode must retain its sandbox-free settings")
	}
	entry := settings.Hooks["PermissionRequest"][0].Hooks[0]
	if entry.Type != "command" || entry.Command == "" || entry.Timeout != 15 || entry.OnFailure != "block" || !containsArg(entry.Args, target) || !containsArg(entry.Args, "-approval-socket") {
		cleanup()
		t.Fatalf("temporary PermissionRequest hook = %#v", entry)
	}
	preTool := settings.Hooks["PreToolUse"][0].Hooks[0]
	if preTool.Type != "command" || preTool.Timeout != 5 || preTool.OnFailure != "block" || !containsArg(preTool.Args, target) {
		cleanup()
		t.Fatalf("temporary PreToolUse guard = %#v", preTool)
	}
	for _, expected := range []string{"--restricted", "--settings", settingsPath, "--strict-mcp-config", "--tools", "Bash", "--permission-mode", "default", "--permission-prompts", "none"} {
		if !containsArg(args, expected) {
			cleanup()
			t.Fatalf("restricted CLI args missing %q: %v", expected, args)
		}
	}
	if containsArg(args, "--safe-mode") {
		cleanup()
		t.Fatalf("permission hook test unexpectedly uses safe-mode: %v", args)
	}
	cleanup()
	socketPath := filepath.Join(tempDir, "approval.sock")
	if _, err := os.Stat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("approval socket remains after cleanup: %v", err)
	}
	if _, err := os.Stat(tempDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary directory remains after cleanup: %v", err)
	}
	if _, err := os.Stat(settingsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary settings remain after cleanup: %v", err)
	}
}

func TestPermissionInnerSandboxTestRequiresActiveStrictSandbox(t *testing.T) {
	if _, _, _, _, err := permissionInnerSandboxTestArgs(strings.NewReader(""), ""); err == nil {
		t.Fatal("inner sandbox test accepted a missing expected outcome")
	}
	args, target, cleanup, audit, err := permissionInnerSandboxTestArgs(strings.NewReader(""), "allow")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cleanup() })
	probe := permissionSandboxProbePath(target)
	settingsPath := ""
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--settings" {
			settingsPath = args[i+1]
		}
	}
	if settingsPath == "" || !validPermissionTarget(target) || !validSandboxProbe(target, probe) {
		t.Fatalf("inner sandbox test paths are invalid: settings=%q target=%q probe=%q", settingsPath, target, probe)
	}
	if permissionTargetState(target) != "absent" || permissionTargetState(probe) != "absent" {
		t.Fatalf("test paths must be absent before approval: target=%s probe=%s", permissionTargetState(target), permissionTargetState(probe))
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(filepath.Dir(target)), "outside", "outer-control.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outer sandbox positive control remains: %v", err)
	}
	settingsBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings permissionHookSettings
	if err := json.Unmarshal(settingsBytes, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Sandbox == nil || !settings.Sandbox.Enabled || !settings.Sandbox.FailIfUnavailable || settings.Sandbox.AllowUnsandboxedCommands || settings.Sandbox.EnableWeakerNestedSandbox {
		t.Fatalf("sandbox settings must require the normal sandbox without fallback: %#v", settings.Sandbox)
	}
	if settings.Sandbox.AutoAllowBashIfSandboxed {
		t.Fatal("sandboxed Bash must still require the PermissionRequest approval")
	}
	for _, deniedPath := range []string{"~/.claude", "~/.claude.json", "~/.config/claude", "~/.ssh", "~/.aws"} {
		found := false
		for _, candidate := range settings.Sandbox.Filesystem.DenyRead {
			if candidate == deniedPath {
				found = true
			}
		}
		if !found {
			t.Errorf("sandbox denyRead is missing credential path %q", deniedPath)
		}
	}
	var rawSettings map[string]any
	if err := json.Unmarshal(settingsBytes, &rawSettings); err != nil {
		t.Fatal(err)
	}
	sandboxJSON := rawSettings["sandbox"].(map[string]any)
	if autoAllow, ok := sandboxJSON["autoAllowBashIfSandboxed"].(bool); !ok || autoAllow {
		t.Fatalf("generated sandbox settings must explicitly encode autoAllowBashIfSandboxed=false: %#v", sandboxJSON)
	}
	if audit == nil || audit.outcomes == nil || audit.target != target || audit.sandboxProbe != probe {
		t.Fatalf("inner sandbox run audit is incomplete: %#v", audit)
	}
	if len(settings.Sandbox.Filesystem.DenyWrite) != 1 || settings.Sandbox.Filesystem.DenyWrite[0] != filepath.Dir(probe) {
		t.Fatalf("sandbox denyWrite = %#v, want only %q", settings.Sandbox.Filesystem.DenyWrite, filepath.Dir(probe))
	}
	command := permissionTestCommand(target, probe)
	preTool := settings.Hooks["PreToolUse"][0].Hooks[0]
	permissionHook := settings.Hooks["PermissionRequest"][0].Hooks[0]
	if !containsArg(preTool.Args, "-sandbox-deny-target") || !containsArg(preTool.Args, probe) || !containsArg(permissionHook.Args, "-sandbox-deny-target") || !containsArg(permissionHook.Args, probe) {
		t.Fatalf("hooks do not validate the fixed sandbox probe: PreToolUse=%#v PermissionRequest=%#v", preTool.Args, permissionHook.Args)
	}
	for _, expected := range []string{"--restricted", "--strict-mcp-config", "--tools", "Bash", "--permission-mode", "default", "--permission-prompts", "none", "--model", "sonnet", "--max-turns", "2", "--no-session-persistence"} {
		if !containsArg(args, expected) {
			t.Fatalf("inner sandbox CLI args missing %q: %v", expected, args)
		}
	}
	if containsArg(args, "--dangerously-disable-sandbox") || containsArg(args, "--no-sandbox") || containsArg(args, "--enable-weaker-nested-sandbox") {
		t.Fatalf("inner sandbox test contains an unsupported sandbox escape: %v", args)
	}
	request := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":` + commandJSONString(t, command) + `}}`
	if _, err := parseToolRequestForMode([]byte(request), target, probe, "PreToolUse"); err != nil {
		t.Fatalf("fixed sandbox probe command rejected: %v", err)
	}
	modified := strings.Replace(request, commandJSONString(t, command), commandJSONString(t, command+"; id"), 1)
	if _, err := parseToolRequestForMode([]byte(modified), target, probe, "PreToolUse"); err == nil {
		t.Fatal("modified sandbox probe command was accepted")
	}
	for _, event := range []string{"PreToolUse", "PermissionRequest"} {
		unsafe := `{"hook_event_name":"` + event + `","tool_name":"Bash","tool_input":{"dangerouslyDisableSandbox":true,"command":` + commandJSONString(t, command) + `}}`
		if _, err := parseToolRequestForMode([]byte(unsafe), target, probe, event); err == nil {
			t.Fatalf("%s request with dangerouslyDisableSandbox=true was accepted", event)
		}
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
	args, err := commandArgs("unused", "", "", true)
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

	args, err := commandArgs("must-not-be-positional", "", "", true)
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
