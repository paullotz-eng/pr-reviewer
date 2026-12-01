package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// claude runs one headless Claude call and returns its structured output,
// which matches schema. With tools, Claude can read the files in dir; without,
// it sees only the prompt.
func claude(
	ctx context.Context, o Options, dir string, tools bool, system, prompt, schema string,
) (json.RawMessage, error) {
	// stream-json (needs --verbose) also carries rate_limit_event lines with plan usage.
	args := []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--json-schema", schema,
		"--strict-mcp-config", "--disable-slash-commands",
		"--system-prompt", system,
	}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if tools {
		args = append(args, "--tools", "Read,Grep,Glob", "--allowedTools", "Read,Grep,Glob")
	} else {
		args = append(args, "--tools", "")
	}

	cmd := exec.CommandContext(ctx, "claude", args...)
	// On cancel (shutdown, timeout) let claude exit cleanly before it is killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()

	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	o.Usage.record(lines)
	res, found := lastResult(lines)
	switch {
	case err != nil:
		return nil, fmt.Errorf("claude: %v: %s %s", err, strings.TrimSpace(stderr.String()), truncate(res.Result, 500))
	case !found:
		return nil, fmt.Errorf("parse claude output: no result in %s", truncate(string(out), 500))
	case res.IsError || len(res.StructuredOutput) == 0 || string(res.StructuredOutput) == "null":
		return nil, fmt.Errorf("claude returned no structured output: %s", truncate(res.Result, 500))
	}
	return res.StructuredOutput, nil
}

// claudeResult is the final line of claude's stream-json output.
type claudeResult struct {
	Type             string          `json:"type"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

// lastResult finds the result line in claude's stream-json output.
func lastResult(lines [][]byte) (claudeResult, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		var res claudeResult
		if json.Unmarshal(lines[i], &res) == nil && res.Type == "result" {
			return res, true
		}
	}
	return claudeResult{}, false
}

// truncate shortens s to at most n bytes, marking the cut with "…".
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
