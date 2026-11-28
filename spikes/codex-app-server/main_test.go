package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestCallCorrelatesResponseAfterNotification(t *testing.T) {
	c, peer := testClient()
	defer peer.Close()
	result := make(chan error, 1)
	go func() {
		_, err := c.call(context.Background(), "thread/start", map[string]any{})
		result <- err
	}()
	request := readRequest(t, peer)
	c.messages <- incoming{message: message{"method": "thread/started", "params": map[string]any{}}}
	c.messages <- incoming{message: message{"id": request["id"], "result": map[string]any{"ok": true}}}
	if err := <-result; err != nil {
		t.Fatalf("call returned error: %v", err)
	}
}

func TestCallReturnsRPCError(t *testing.T) {
	c, peer := testClient()
	defer peer.Close()
	result := make(chan error, 1)
	go func() {
		_, err := c.call(context.Background(), "turn/start", map[string]any{})
		result <- err
	}()
	request := readRequest(t, peer)
	c.messages <- incoming{message: message{"id": request["id"], "error": map[string]any{"code": -32000, "message": "rejected"}}}
	if err := <-result; err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("expected propagated RPC error, got %v", err)
	}
}

func TestCallTimesOutWithoutResponse(t *testing.T) {
	c, peer := testClient()
	defer peer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := c.call(ctx, "initialize", map[string]any{})
		result <- err
	}()
	_ = readRequest(t, peer)
	if err := <-result; err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestCallAnswersApprovalRequestWithSameID(t *testing.T) {
	c, peer := testClient()
	defer peer.Close()
	c.decision = "decline"
	result := make(chan error, 1)
	go func() {
		_, err := c.call(context.Background(), "turn/start", map[string]any{})
		result <- err
	}()
	request := readRequest(t, peer)
	c.messages <- incoming{message: message{
		"id":     "approval-7",
		"method": "item/commandExecution/requestApproval",
		"params": map[string]any{"command": "pwd", "cwd": "/workspace", "itemId": "item-3"},
	}}
	var approval message
	if err := json.NewDecoder(bufio.NewReader(peer)).Decode(&approval); err != nil {
		t.Fatalf("read approval response: %v", err)
	}
	if approval["id"] != "approval-7" {
		t.Fatalf("approval response ID = %v, want approval-7", approval["id"])
	}
	decision := nestedString(approval, "result", "decision")
	if decision != "decline" {
		t.Fatalf("approval decision = %q, want decline", decision)
	}
	c.messages <- incoming{message: message{"id": request["id"], "result": map[string]any{}}}
	if err := <-result; err != nil {
		t.Fatalf("call returned error: %v", err)
	}
}

func TestApprovalRequestWithoutReviewDetailsIsDeclined(t *testing.T) {
	c := &client{decision: "ask"}
	decision, err := c.approvalDecision("item/commandExecution/requestApproval", 1, map[string]any{"cwd": "/workspace"})
	if err != nil || decision != "decline" {
		t.Fatalf("approvalDecision() = %q, %v; want decline, nil", decision, err)
	}
}

func TestUnknownApprovalRequestIsRejected(t *testing.T) {
	c := &client{}
	err := c.answerServerRequest(message{"id": 1, "method": "item/permissions/requestApproval", "params": map[string]any{}})
	if err == nil {
		t.Fatal("answerServerRequest() accepted an unknown permission request")
	}
}

func TestCompletedTurnStatusDistinguishesTerminalOutcomes(t *testing.T) {
	for _, status := range []string{"completed", "interrupted", "failed"} {
		t.Run(status, func(t *testing.T) {
			notification := message{"params": map[string]any{
				"threadId": "thread-1",
				"turn":     map[string]any{"id": "turn-1", "status": status},
			}}
			got, err := completedTurnStatus(notification, "thread-1", "turn-1")
			if err != nil || got != status {
				t.Fatalf("completedTurnStatus() = %q, %v; want %q, nil", got, err, status)
			}
		})
	}
}

func TestCompletedTurnStatusRejectsOtherTurn(t *testing.T) {
	notification := message{"params": map[string]any{
		"threadId": "thread-1",
		"turn":     map[string]any{"id": "turn-other", "status": "completed"},
	}}
	if _, err := completedTurnStatus(notification, "thread-1", "turn-1"); err == nil {
		t.Fatal("completedTurnStatus() accepted a completion for another turn")
	}
}

func testClient() (*client, *io.PipeReader) {
	reader, writer := io.Pipe()
	return &client{stdin: writer, messages: make(chan incoming), decision: "decline"}, reader
}

func readRequest(t *testing.T, peer *io.PipeReader) message {
	t.Helper()
	var request message
	if err := json.NewDecoder(bufio.NewReader(peer)).Decode(&request); err != nil {
		t.Fatalf("read JSON-RPC request: %v", err)
	}
	return request
}
