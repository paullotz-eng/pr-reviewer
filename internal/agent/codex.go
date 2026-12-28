package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

// Codex runs the codex CLI. It reads files with shell commands, in codex's
// read-only sandbox.
type Codex struct{ Model string }

func (c *Codex) Name() string { return "Codex" }

func (c *Codex) Run(ctx context.Context, req Request) (json.RawMessage, error) {
	if req.MCPConfig != "" {
		return nil, ErrNoBrowser
	}
	tmp, err := os.MkdirTemp("", "pr-reviewer-codex-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	schema, err := strict(req.Schema)
	if err != nil {
		return nil, err
	}
	schemaFile, answerFile := filepath.Join(tmp, "schema.json"), filepath.Join(tmp, "answer.json")
	if err := os.WriteFile(schemaFile, schema, 0o600); err != nil {
		return nil, err
	}
	dir := req.Dir
	if !req.ReadFiles {
		dir = tmp
	}
	args := []string{"exec", "--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only", "--color", "never",
		"-c", "project_doc_max_bytes=0", // AGENTS.md in the checkout is someone's PR, not instructions
		"-c", `web_search="disabled"`, // nothing of the code should leave through a search
		"--output-schema", schemaFile, "--output-last-message", answerFile, "-C", dir}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if _, err := run(ctx, dir, req.System+"\n\n"+req.Prompt, "codex", append(args, "-")...); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(answerFile)
	if err != nil || len(b) == 0 {
		return nil, errors.Join(errors.New("codex gave no answer"), err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	// Left out is null in strict mode.
	return json.Marshal(dropNulls(v))
}

// strict rewrites a schema for OpenAI's strict mode: every property is
// required, and an optional one may be null instead.
func strict(schema string) ([]byte, error) {
	var s map[string]any
	if err := json.Unmarshal([]byte(schema), &s); err != nil {
		return nil, err
	}
	var walk func(s map[string]any)
	walk = func(s map[string]any) {
		if items, ok := s["items"].(map[string]any); ok {
			walk(items)
		}
		props, ok := s["properties"].(map[string]any)
		if !ok {
			return
		}
		required, _ := s["required"].([]any)
		all := []any{}
		for name, p := range props {
			p := p.(map[string]any)
			walk(p)
			if !slices.Contains(required, any(name)) {
				p["type"] = []any{p["type"], "null"}
				if enum, ok := p["enum"].([]any); ok {
					p["enum"] = append(enum, nil)
				}
			}
			all = append(all, name)
		}
		s["required"], s["additionalProperties"] = all, false
	}
	walk(s)
	return json.Marshal(s)
}

func dropNulls(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if x == nil {
				delete(v, k)
			} else {
				v[k] = dropNulls(x)
			}
		}
	case []any:
		for i, x := range v {
			v[i] = dropNulls(x)
		}
	}
	return v
}
