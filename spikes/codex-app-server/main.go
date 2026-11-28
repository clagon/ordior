// Command appserver exercises the Codex app-server JSON-RPC lifecycle.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
)

type message map[string]any

func main() {
	prompt := flag.String("prompt", "Reply with exactly: app-server-ok", "single-turn prompt")
	flag.Parse()
	cmd := exec.Command("codex", "app-server", "--listen", "stdio://")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		log.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		log.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		log.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	r := bufio.NewReader(out)
	w := bufio.NewWriter(in)
	requestID := 0
	send := func(method string, params any) int {
		requestID++
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": requestID, "method": method, "params": params})
		fmt.Fprintln(w, string(b))
		if err := w.Flush(); err != nil {
			log.Fatal(err)
		}
		return requestID
	}
	await := func(id int) message {
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				log.Fatal(err)
			}
			var m message
			if json.Unmarshal(line, &m) != nil {
				continue
			}
			if m["id"] == float64(id) {
				return m
			}
			observe(m)
		}
	}
	result := await(send("initialize", map[string]any{"clientInfo": map[string]string{"name": "ordior-spike", "title": "Ordior verification spike", "version": "0.0.1"}}))
	if result["error"] != nil {
		log.Fatalf("initialize: %v", result["error"])
	}
	fmt.Println("initialize: ok")
	_, _ = io.WriteString(w, "{\"jsonrpc\":\"2.0\",\"method\":\"initialized\",\"params\":{}}\n")
	_ = w.Flush()
	thread := await(send("thread/start", map[string]any{"cwd": ".", "approvalPolicy": "never", "sandbox": "read-only"}))
	if thread["error"] != nil {
		log.Fatalf("thread/start: %v", thread["error"])
	}
	threadID := threadIDFrom(thread)
	fmt.Printf("thread/start: threadId=%s\n", threadID)
	turn := await(send("turn/start", map[string]any{"threadId": threadID, "input": []any{map[string]any{"type": "text", "text": *prompt}}}))
	if turn["error"] != nil {
		log.Fatalf("turn/start: %v", turn["error"])
	}
	fmt.Println("turn/start: accepted")
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			log.Fatal(err)
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		observe(m)
		if m["method"] == "turn/completed" {
			break
		}
	}
}

func observe(m message) {
	method, _ := m["method"].(string)
	if method == "item/agentMessage/delta" {
		params, _ := m["params"].(map[string]any)
		fmt.Print(params["delta"])
		return
	}
	if method != "" {
		fmt.Printf("\nnotification: %s\n", method)
	}
	if m["error"] != nil {
		fmt.Printf("rpc error: %v\n", m["error"])
	}
}

func threadIDFrom(m message) string {
	b, _ := json.Marshal(m["result"])
	var result map[string]any
	_ = json.Unmarshal(b, &result)
	thread, _ := result["thread"].(map[string]any)
	id, _ := thread["id"].(string)
	return strings.TrimSpace(id)
}
