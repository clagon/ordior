package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	if second.message.Type != "result" || second.message.Result != "ok" || second.message.IsError {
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
	if line.message.Error != "rate_limit" || line.message.ErrorCode == nil || *line.message.ErrorCode != 429 {
		t.Fatalf("retry event = %#v", line.message)
	}
}
