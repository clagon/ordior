// Command appserver exercises the Codex app-server JSON-RPC lifecycle.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

type message map[string]any

type incoming struct {
	message message
	err     error
}

type client struct {
	ctx       context.Context
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	messages  chan incoming
	sequence  int
	decision  string
	threadID  string
	turnID    string
	completed *message
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "app-server:", err)
		os.Exit(1)
	}
}

func run() error {
	prompt := flag.String("prompt", "Reply with exactly: app-server-ok", "single-turn prompt")
	resumeID := flag.String("resume", "", "resume an existing thread ID")
	approval := flag.String("approval", "decline", "approval handling: decline, cancel, or ask interactively")
	interruptAfter := flag.Duration("interrupt-after", 0, "request turn/interrupt after this delay")
	killAfter := flag.Duration("kill-server-after", 0, "kill the app-server after this delay (abnormal-exit verification)")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall operation timeout")
	flag.Parse()
	if *approval != "decline" && *approval != "cancel" && *approval != "ask" {
		return fmt.Errorf("invalid -approval %q", *approval)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--listen", "stdio://")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	waited := false
	defer func() {
		cancel()
		if !waited {
			select {
			case <-wait:
				waited = true
				return
			default:
			}
			_ = cmd.Process.Kill()
			<-wait
			waited = true
		}
	}()
	c := &client{ctx: ctx, cmd: cmd, stdin: stdin, messages: make(chan incoming, 16), decision: *approval}
	go c.read(ctx, stdout)

	initialize, err := c.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "ordior-spike", "title": "Ordior verification spike", "version": "0.0.2"}})
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if initialize == nil {
		return errors.New("initialize returned no result")
	}
	fmt.Println("initialize: ok")
	if err := c.notify("initialized", map[string]any{}); err != nil {
		return err
	}

	if *resumeID == "" {
		result, err := c.call(ctx, "thread/start", map[string]any{"cwd": ".", "approvalPolicy": "untrusted", "sandbox": "read-only"})
		if err != nil {
			return fmt.Errorf("thread/start: %w", err)
		}
		c.threadID = nestedString(result, "thread", "id")
	} else {
		result, err := c.call(ctx, "thread/resume", map[string]any{"threadId": *resumeID, "cwd": ".", "approvalPolicy": "untrusted", "sandbox": "read-only"})
		if err != nil {
			return fmt.Errorf("thread/resume: %w", err)
		}
		c.threadID = nestedString(result, "thread", "id")
		if c.threadID != *resumeID {
			return fmt.Errorf("thread/resume returned ID %q, expected %q", c.threadID, *resumeID)
		}
	}
	if c.threadID == "" {
		return errors.New("thread response did not contain thread.id")
	}
	fmt.Printf("thread: id=%s resumed=%t\n", c.threadID, *resumeID != "")

	result, err := c.call(ctx, "turn/start", map[string]any{"threadId": c.threadID, "input": []any{map[string]any{"type": "text", "text": *prompt}}})
	if err != nil {
		return fmt.Errorf("turn/start: %w", err)
	}
	c.turnID = nestedString(result, "turn", "id")
	if c.turnID == "" {
		return errors.New("turn/start response did not contain turn.id")
	}
	fmt.Printf("turn/start: id=%s accepted\n", c.turnID)

	if *killAfter > 0 {
		timer := time.NewTimer(*killAfter)
		defer timer.Stop()
		for c.completed == nil {
			select {
			case <-ctx.Done():
				return fmt.Errorf("waiting to terminate app-server: %w", ctx.Err())
			case <-timer.C:
				if err := cmd.Process.Kill(); err != nil {
					return fmt.Errorf("kill app-server: %w", err)
				}
				err := <-wait
				waited = true
				fmt.Printf("app-server exited while turn %s was running: %v\n", c.turnID, err)
				return fmt.Errorf("app-server terminated before turn/completed (turnId=%s)", c.turnID)
			case item := <-c.messages:
				if item.err != nil {
					return fmt.Errorf("app-server stream ended before turn/completed: %w", item.err)
				}
				if err := c.handle(item.message); err != nil {
					return err
				}
			}
		}
	}

	var interrupt <-chan time.Time
	var interruptTimer *time.Timer
	if *interruptAfter > 0 {
		interruptTimer = time.NewTimer(*interruptAfter)
		defer interruptTimer.Stop()
		interrupt = interruptTimer.C
	}
	interruptSent := false
	for c.completed == nil {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for turn/completed: %w", ctx.Err())
		case <-interrupt:
			interrupt = nil
			interruptSent = true
			if _, err := c.call(ctx, "turn/interrupt", map[string]any{"threadId": c.threadID, "turnId": c.turnID}); err != nil {
				return fmt.Errorf("turn/interrupt: %w", err)
			}
			fmt.Printf("turn/interrupt: requested turnId=%s\n", c.turnID)
		case item := <-c.messages:
			if item.err != nil {
				return fmt.Errorf("app-server stream ended before turn/completed: %w", item.err)
			}
			if err := c.handle(item.message); err != nil {
				return err
			}
		}
	}
	status, err := completedTurnStatus(*c.completed, c.threadID, c.turnID)
	if err != nil {
		return err
	}
	fmt.Printf("turn/completed: id=%s status=%s interrupted=%t\n", c.turnID, status, interruptSent)
	if status == "failed" {
		return fmt.Errorf("turn %s failed", c.turnID)
	}
	if interruptSent && status != "interrupted" {
		return fmt.Errorf("turn/interrupt returned unexpected terminal status %q", status)
	}
	if !interruptSent && status != "completed" {
		return fmt.Errorf("turn ended unexpectedly with status %q", status)
	}
	return nil
}

func (c *client) read(ctx context.Context, stdout io.Reader) {
	emit := func(item incoming) bool {
		select {
		case c.messages <- item:
			return true
		case <-ctx.Done():
			return false
		}
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var m message
		if err := json.Unmarshal(scanner.Bytes(), &m); err != nil {
			_ = emit(incoming{err: fmt.Errorf("decode app-server JSON: %w", err)})
			return
		}
		if !emit(incoming{message: m}) {
			return
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	_ = emit(incoming{err: err})
}

func (c *client) notify(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *client) call(ctx context.Context, method string, params any) (map[string]any, error) {
	c.sequence++
	id := c.sequence
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%s response: %w", method, ctx.Err())
		case item := <-c.messages:
			if item.err != nil {
				return nil, fmt.Errorf("%s response: %w", method, item.err)
			}
			m := item.message
			if m["method"] != nil && m["id"] != nil {
				if err := c.answerServerRequest(m); err != nil {
					return nil, err
				}
				continue
			}
			if fmt.Sprint(m["id"]) == fmt.Sprint(id) {
				if m["error"] != nil {
					return nil, fmt.Errorf("%s returned RPC error: %v", method, m["error"])
				}
				result, _ := m["result"].(map[string]any)
				return result, nil
			}
			if err := c.handle(m); err != nil {
				return nil, err
			}
		}
	}
}

func (c *client) handle(m message) error {
	method, _ := m["method"].(string)
	if method != "" && m["id"] != nil {
		return c.answerServerRequest(m)
	}
	if method == "item/agentMessage/delta" {
		fmt.Print(nestedString(m, "params", "delta"))
		return nil
	}
	if method == "turn/completed" {
		copy := m
		c.completed = &copy
	}
	if method != "" {
		fmt.Printf("\nnotification: %s\n", method)
	}
	if m["error"] != nil {
		return fmt.Errorf("app-server RPC error: %v", m["error"])
	}
	return nil
}

func (c *client) answerServerRequest(m message) error {
	id := m["id"]
	method, _ := m["method"].(string)
	if method != "item/commandExecution/requestApproval" && method != "execCommandApproval" {
		return fmt.Errorf("unsupported app-server request %q (id=%v)", method, id)
	}
	params, _ := m["params"].(map[string]any)
	decision, err := c.approvalDecision(method, id, params)
	if err != nil {
		return err
	}
	var result any
	switch method {
	case "item/commandExecution/requestApproval":
		result = map[string]any{"decision": decision}
	case "execCommandApproval":
		legacyDecision := map[string]string{"accept": "approved", "decline": "denied", "cancel": "abort"}[decision]
		if legacyDecision == "" {
			return fmt.Errorf("unsupported legacy approval decision %q", decision)
		}
		result = map[string]any{"decision": legacyDecision}
	default:
		return fmt.Errorf("unsupported app-server request %q (id=%v)", method, id)
	}
	fmt.Printf("approval request: method=%s id=%v decision=%s\n", method, id, decision)
	return c.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (c *client) approvalDecision(method string, id any, params map[string]any) (string, error) {
	if !hasApprovalDetails(method, params) {
		fmt.Fprintf(os.Stderr, "Declining approval request %v: command, working directory, or item ID is missing\n", id)
		return "decline", nil
	}
	if c.decision != "ask" {
		return c.decision, nil
	}
	request, err := json.MarshalIndent(params, "", "  ")
	if err != nil {
		return "decline", nil
	}
	fmt.Fprintf(os.Stderr, "Approval required (%s, request %v). Review the full request before deciding:\n%s\nEnter accept, decline, or cancel: ", method, id, request)
	answer := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		if scanner.Scan() {
			answer <- strings.TrimSpace(scanner.Text())
		} else {
			answer <- ""
		}
	}()
	select {
	case <-c.ctx.Done():
		return "", fmt.Errorf("waiting for approval decision: %w", c.ctx.Err())
	case decision := <-answer:
		if decision != "accept" && decision != "decline" && decision != "cancel" {
			return "", fmt.Errorf("invalid approval response %q", decision)
		}
		return decision, nil
	}
}

func (c *client) write(m any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(c.stdin, string(b)); err != nil {
		return fmt.Errorf("write app-server request: %w", err)
	}
	return nil
}

func hasApprovalDetails(method string, params map[string]any) bool {
	if params == nil || nestedString(params, "cwd") == "" {
		return false
	}
	switch method {
	case "item/commandExecution/requestApproval":
		return nestedString(params, "itemId") != "" && nestedString(params, "command") != ""
	case "execCommandApproval":
		command, ok := params["command"].([]any)
		if !ok || len(command) == 0 {
			return false
		}
		_, hasCallID := params["callId"].(string)
		_, hasConversationID := params["conversationId"].(string)
		return hasCallID && hasConversationID
	default:
		return false
	}
}

func nestedMap(m map[string]any, keys ...string) map[string]any {
	var value any = m
	for _, key := range keys {
		parent, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = parent[key]
	}
	result, _ := value.(map[string]any)
	return result
}

func nestedString(m map[string]any, keys ...string) string {
	var value any = m
	for _, key := range keys {
		parent, ok := value.(map[string]any)
		if !ok {
			return ""
		}
		value = parent[key]
	}
	result, _ := value.(string)
	return strings.TrimSpace(result)
}

func completedTurnStatus(notification message, threadID, turnID string) (string, error) {
	params := nestedMap(notification, "params")
	turn := nestedMap(notification, "params", "turn")
	if got := nestedString(params, "threadId"); got != threadID {
		return "", fmt.Errorf("turn/completed thread ID %q does not match active thread %q", got, threadID)
	}
	if got := nestedString(turn, "id"); got != turnID {
		return "", fmt.Errorf("turn/completed turn ID %q does not match active turn %q", got, turnID)
	}
	status := nestedString(turn, "status")
	if status != "completed" && status != "interrupted" && status != "failed" {
		return "", fmt.Errorf("turn/completed had unknown status %q", status)
	}
	return status, nil
}
