package agent

import (
	"context"
	"encoding/json"
)

// Command is any agent: a shell command that runs in the directory to read,
// gets the whole prompt on stdin and prints the answer. What it may do is up
// to the command: give it read-only tools.
type Command struct{ Shell string }

func (c *Command) Name() string { return "The agent" }

func (c *Command) Run(ctx context.Context, req Request) (json.RawMessage, error) {
	if req.MCPConfig != "" {
		return nil, ErrNoBrowser
	}
	return answer(req, func(prompt string) (string, error) {
		out, err := run(ctx, req.Dir, req.System+"\n\n"+prompt, "sh", "-c", c.Shell)
		return string(out), err
	})
}
