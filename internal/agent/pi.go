package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Pi runs pi (https://pi.dev).
type Pi struct{ Model string }

func (p *Pi) Name() string { return "Pi" }

func (p *Pi) Run(ctx context.Context, req Request) (json.RawMessage, error) {
	args, err := p.args(req)
	if err != nil {
		return nil, err
	}
	return answer(req, func(prompt string) (string, error) {
		out, err := run(ctx, req.Dir, prompt, "pi", args...)
		if err != nil {
			return "", err
		}
		return lastMessage(out)
	})
}

func (p *Pi) args(req Request) ([]string, error) {
	// The checkout is someone's PR: none of its instructions, extensions or
	// skills are loaded.
	args := []string{"--print", "--mode", "json", "--no-session", "--no-skills", "--no-prompt-templates", "--no-context-files",
		"--system-prompt", req.System}
	if p.Model != "" {
		args = append(args, "--model", p.Model)
	}
	var tools []string
	if req.ReadFiles {
		tools = []string{"read", "grep", "find", "ls"}
	}
	if req.MCPConfig == "" {
		args = append(args, "--no-approve", "--no-extensions", "--no-mcp")
	} else {
		// Pi reads MCP servers from the project's config. Dir is this app's own
		// folder then, so it can be trusted.
		if err := writePiMCP(req); err != nil {
			return nil, err
		}
		args = append(args, "--approve")
		for _, t := range req.AllowTools {
			tools = append(tools, t+"__*")
		}
	}
	if tools == nil {
		return append(args, "--no-tools"), nil
	}
	return append(args, "--tools", strings.Join(tools, ",")), nil
}

func writePiMCP(req Request) error {
	var cfg struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(req.MCPConfig), &cfg); err != nil {
		return err
	}
	for _, s := range cfg.Servers {
		s["exposure"] = "direct" // the model sees the tools from the start
	}
	b, _ := json.Marshal(cfg)
	if err := os.MkdirAll(filepath.Join(req.Dir, ".pi"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(req.Dir, ".pi", "mcp.json"), b, 0o600)
}

// lastMessage is the text of the last assistant message in pi's events.
func lastMessage(events []byte) (string, error) {
	text, err := "", errors.New("pi gave no answer")
	for _, line := range bytes.Split(events, []byte("\n")) {
		var e struct {
			Type    string
			Message struct {
				Role, StopReason, ErrorMessage string
				Content                        json.RawMessage
			}
		}
		if json.Unmarshal(line, &e) != nil || e.Type != "message_end" || e.Message.Role != "assistant" {
			continue
		}
		if e.Message.StopReason == "error" || e.Message.StopReason == "aborted" {
			err = errors.New("pi: " + e.Message.ErrorMessage)
			continue
		}
		var parts []struct{ Type, Text string }
		json.Unmarshal(e.Message.Content, &parts)
		text, err = "", nil
		for _, p := range parts {
			if p.Type == "text" {
				text += p.Text
			}
		}
	}
	return text, err
}
