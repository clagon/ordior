package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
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
		{name: "interrupt without result", interrupted: true, wantState: "interrupted", wantError: true, wantInterrupt: true},
		{name: "failure after interrupt", interrupted: true, waitErr: errors.New("signal delivery failed"), wantState: "failed", wantError: true},
		{name: "failed result after interrupt", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "error_during_execution", IsError: true}, waitErr: errors.New("exit 130"), wantState: "failed", wantError: true},
		{name: "completed during interrupt", interrupted: true, resultSeen: true, result: streamMessage{Subtype: "success"}, wantState: "completed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, err := finishRun(test.interrupted, test.killed, test.resultSeen, test.result, test.waitErr)
			if state != test.wantState || (err != nil) != test.wantError || errors.Is(err, errInterrupted) != test.wantInterrupt {
				t.Fatalf("finishRun() = (%q, %v), want (%q, wantError=%t, wantInterrupt=%t)", state, err, test.wantState, test.wantError, test.wantInterrupt)
			}
		})
	}

	command := exec.Command("sh", "-c", "exit 130")
	if err := command.Run(); err == nil {
		t.Fatal("exit 130 command unexpectedly succeeded")
	} else {
		state, finishErr := finishRun(true, false, false, streamMessage{}, err)
		if state != "interrupted" || !errors.Is(finishErr, errInterrupted) {
			t.Fatalf("finishRun(SIGINT) = (%q, %v), want interrupted", state, finishErr)
		}
	}
}
