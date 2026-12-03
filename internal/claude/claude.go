// Package claude runs headless calls to the claude CLI and keeps track of
// the plan usage it reports.
package claude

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

// Client runs claude calls.
type Client struct {
	Model string        // "" = the claude CLI default
	Usage *UsageTracker // records the plan usage claude reports (nil = off)
}

// Request is one claude call.
type Request struct {
	System string // system prompt
	Prompt string
	Schema string // JSON schema of the answer

	Dir       string // working directory
	ReadFiles bool   // let Claude read the files in Dir; otherwise it sees only the prompt

	AddDirs    []string // more directories Claude may read (with ReadFiles)
	MCPConfig  string   // JSON config of MCP servers to start ("" = none)
	AllowTools []string // more tools Claude may use, e.g. "mcp__playwright" for all of a server's tools
}

// Run makes a headless claude call and returns its structured output, which
// matches req.Schema.
func (c *Client) Run(ctx context.Context, req Request) (json.RawMessage, error) {
	// stream-json (needs --verbose) also carries rate_limit_event lines with plan usage.
	args := []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--json-schema", req.Schema,
		"--strict-mcp-config", "--disable-slash-commands",
		"--system-prompt", req.System,
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if req.MCPConfig != "" {
		args = append(args, "--mcp-config", req.MCPConfig)
	}
	for _, dir := range req.AddDirs {
		args = append(args, "--add-dir", dir)
	}
	allowed := req.AllowTools
	if req.ReadFiles {
		args = append(args, "--tools", "Read,Grep,Glob")
		allowed = append([]string{"Read", "Grep", "Glob"}, allowed...)
	} else {
		args = append(args, "--tools", "")
	}
	if len(allowed) > 0 {
		args = append(args, "--allowedTools", strings.Join(allowed, ","))
	}

	cmd := exec.CommandContext(ctx, "claude", args...)
	// On cancel (shutdown, timeout) let claude exit cleanly before it is killed.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = req.Dir
	cmd.Stdin = strings.NewReader(req.Prompt)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()

	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	c.Usage.record(lines)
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

// result is the final line of claude's stream-json output.
type result struct {
	Type             string          `json:"type"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

// lastResult finds the result line in claude's stream-json output.
func lastResult(lines [][]byte) (result, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		var res result
		if json.Unmarshal(lines[i], &res) == nil && res.Type == "result" {
			return res, true
		}
	}
	return result{}, false
}

// truncate shortens s to at most n bytes, marking the cut with "…".
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
