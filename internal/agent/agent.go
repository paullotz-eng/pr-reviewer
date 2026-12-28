// Package agent runs headless calls to a coding agent: the claude CLI, pi,
// codex, or any command you set. Each gets a prompt and a JSON schema, may
// read files, and answers with JSON of that schema.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Agent makes one call at a time; calls may run in parallel.
type Agent interface {
	// Run returns an answer that matches req.Schema.
	Run(ctx context.Context, req Request) (json.RawMessage, error)
	Name() string
}

// Request is one call.
type Request struct {
	System string // system prompt
	Prompt string
	Schema string // JSON schema of the answer

	Dir       string // working directory
	ReadFiles bool   // let the agent read the files in Dir; otherwise it sees only the prompt

	AddDirs    []string // more directories it may read (with ReadFiles)
	MCPConfig  string   // JSON config of MCP servers to start ("" = none)
	AllowTools []string // more tools it may use, e.g. "mcp__playwright" for all of a server's tools
}

// ErrNoBrowser is returned by agents that can't run UI tests here.
var ErrNoBrowser = errors.New("this agent can't drive a browser from here: UI tests need agent = claude or agent = pi")

// New returns the agent called kind: claude, pi or codex. command, if set, is
// used instead: any shell command that reads the prompt from stdin and prints
// the answer. usage records the plan usage, which only claude reports.
func New(kind, command, model string, usage *UsageTracker) (Agent, error) {
	switch {
	case command != "":
		return &Command{command}, nil
	case kind == "claude":
		return &Claude{Model: model, Usage: usage}, nil
	case kind == "pi":
		return &Pi{model}, nil
	case kind == "codex":
		return &Codex{model}, nil
	}
	return nil, fmt.Errorf("unknown agent %q: use claude, pi or codex, or set agent-command", kind)
}

// run starts a command in dir with the prompt on stdin and returns its output.
func run(ctx context.Context, dir, stdin, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// On cancel (shutdown, timeout) let it exit cleanly before it is killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s: %v: %s", name, err, tail(strings.TrimSpace(stderr.String()), 1000))
	}
	return out, nil
}

// answer asks an agent that has no schema option of its own: the schema goes
// into the prompt, and an answer that doesn't match gets a second try.
func answer(req Request, ask func(prompt string) (string, error)) (json.RawMessage, error) {
	prompt := req.Prompt + "\n\nAnswer with one JSON object that matches this JSON schema, and nothing else: no text around it, no code fence.\n" + req.Schema
	for try := 1; ; try++ {
		text, err := ask(prompt)
		if err != nil {
			return nil, err
		}
		out, err := findJSON(text, req.Schema)
		if err == nil {
			return out, nil
		}
		if try == 2 {
			return nil, fmt.Errorf("no usable answer: %w: %s", err, truncate(text, 300))
		}
		prompt += "\n\nYour last answer was not usable: " + err.Error() + ". This was it:\n" + truncate(text, 100_000)
	}
}

// findJSON returns the JSON object in text that matches schema. Models like to
// put a sentence or a code fence around it.
func findJSON(text, schema string) (json.RawMessage, error) {
	var sch map[string]any
	if err := json.Unmarshal([]byte(schema), &sch); err != nil {
		return nil, err
	}
	err := errors.New("there is no JSON object in it")
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		var raw json.RawMessage
		if json.NewDecoder(strings.NewReader(text[i:])).Decode(&raw) != nil {
			continue
		}
		var v any
		json.Unmarshal(raw, &v)
		if problem := check(v, sch, "the answer"); problem != nil {
			err = problem
			i += len(raw) - 1 // not the objects inside it
			continue
		}
		return raw, nil
	}
	return nil, err
}

// check reports how v doesn't match a schema. It knows what this app's
// schemas use: type, enum, required, properties and items.
func check(v any, schema map[string]any, at string) error {
	ok := true
	switch schema["type"] {
	case "object":
		_, ok = v.(map[string]any)
	case "array":
		_, ok = v.([]any)
	case "string":
		_, ok = v.(string)
	case "boolean":
		_, ok = v.(bool)
	case "integer":
		n, isNumber := v.(float64)
		ok = isNumber && n == float64(int64(n))
	}
	if !ok {
		return fmt.Errorf("%s should be of type %v", at, schema["type"])
	}
	if enum, has := schema["enum"].([]any); has && !slices.Contains(enum, v) {
		return fmt.Errorf("%s should be one of %v", at, enum)
	}
	switch v := v.(type) {
	case map[string]any:
		required, _ := schema["required"].([]any)
		for _, k := range required {
			if _, has := v[k.(string)]; !has {
				return fmt.Errorf("%s has no %q", at, k)
			}
		}
		props, _ := schema["properties"].(map[string]any)
		for k, p := range props {
			if x, has := v[k]; has {
				if err := check(x, p.(map[string]any), at+"."+k); err != nil {
					return err
				}
			}
		}
	case []any:
		if items, has := schema["items"].(map[string]any); has {
			for i, x := range v {
				if err := check(x, items, fmt.Sprintf("%s[%d]", at, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// truncate shortens s to at most n bytes, marking the cut with "…".
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// tail returns the last n bytes of s: errors come at the end.
func tail(s string, n int) string {
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
