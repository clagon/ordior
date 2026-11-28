// Command claude-code runs the installed Claude Code CLI as a small verification client.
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
	"os/signal"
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
	ErrorCode         *int              `json:"error_status"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
}

type streamLine struct {
	message streamMessage
	err     error
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "claude-code:", err)
		os.Exit(1)
	}
}

func run() error {
	cli := flag.String("cli", "claude", "Claude Code executable")
	prompt := flag.String("prompt", "Reply with exactly: claude-code-ok", "single-turn prompt")
	resumeID := flag.String("resume", "", "resume an existing session ID")
	allowedTools := flag.String("allowed-tools", "", "tools to allow without prompting")
	timeout := flag.Duration("timeout", 3*time.Minute, "overall operation timeout")
	interruptAfter := flag.Duration("interrupt-after", 0, "send SIGINT after this delay")
	killAfter := flag.Duration("kill-after", 0, "kill the CLI after this delay (abnormal-exit verification)")
	flag.Parse()
	if *interruptAfter > 0 && *killAfter > 0 {
		return errors.New("-interrupt-after and -kill-after cannot be combined")
	}

	ctx, timeoutCancel := context.WithTimeout(context.Background(), *timeout)
	defer timeoutCancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	args := []string{"--safe-mode", "--print", *prompt, "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--permission-mode", "dontAsk", "--permission-prompts", "none"}
	if *allowedTools != "" {
		args = append(args, "--allowedTools", *allowedTools)
	}
	if *resumeID != "" {
		args = append(args, "--resume", *resumeID)
	}
	cmd := exec.CommandContext(ctx, *cli, args...)
	cmd.Stdin = strings.NewReader("")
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
	resultError := false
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
			fmt.Println("process: SIGINT sent")
		case <-timer:
			timer = nil
			if *killAfter > 0 {
				if err := cmd.Process.Kill(); err != nil {
					return fmt.Errorf("kill Claude Code: %w", err)
				}
				killed = true
				fmt.Println("process: killed before result")
			} else {
				if err := cmd.Process.Signal(os.Interrupt); err != nil {
					return fmt.Errorf("interrupt Claude Code: %w", err)
				}
				interrupted = true
				fmt.Println("process: SIGINT sent")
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
					return fmt.Errorf("Claude Code exited before result (session=%t)", sessionID != "")
				}
				if interrupted {
					fmt.Printf("terminal: interrupted result=%t exit=%v\n", resultSeen, waitErr)
					return nil
				}
				if resultError {
					return errors.New("Claude Code returned an error result")
				}
				if waitErr != nil {
					return fmt.Errorf("Claude Code exited without success: %w", waitErr)
				}
				if !resultSeen {
					return errors.New("Claude Code exited without a result event")
				}
				return nil
			}
			if line.message.SessionID != "" && *resumeID != "" && line.message.SessionID != *resumeID {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return errors.New("resumed session ID did not match requested session")
			}
			if line.message.SessionID != "" && sessionID == "" {
				sessionID = line.message.SessionID
				fmt.Printf("session: id=%s resumed=%t\n", sessionID, *resumeID != "")
				if *interruptAfter > 0 || *killAfter > 0 {
					delay := *interruptAfter
					if *killAfter > 0 {
						delay = *killAfter
					}
					trigger = time.NewTimer(delay)
					timer = trigger.C
				}
			}
			fmt.Printf("event: type=%s subtype=%s\n", line.message.Type, line.message.Subtype)
			if line.message.Subtype == "api_retry" {
				fmt.Printf("api_retry: category=%s status=%v\n", line.message.Error, line.message.ErrorCode)
			}
			if line.message.Type == "result" {
				resultSeen = true
				resultError = line.message.IsError
				fmt.Printf("result: error=%t denials=%d detail=%s\n", resultError, len(line.message.PermissionDenials), line.message.Error)
				if line.message.Result != "" {
					fmt.Printf("text: %s\n", strings.TrimSpace(line.message.Result))
				}
			}
		}
	}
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
