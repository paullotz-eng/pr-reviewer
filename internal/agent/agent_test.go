package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const schema = `{"type":"object","required":["n","items"],"properties":{"n":{"type":"integer"},"note":{"type":"string"},
	"items":{"type":"array","items":{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["a","b"]}}}}}}`

func TestFindJSON(t *testing.T) {
	good := `{"n": 1, "items": [{"kind": "a"}]}`
	for name, text := range map[string]string{"bare": good, "fence": "Here:\n```json\n" + good + "\n```\nDone.", "after another": `{"x": 1} ` + good, "a brace before": "use {x} " + good} {
		if got, err := findJSON(text, schema); err != nil || string(got) != good {
			t.Errorf("%s: got %s, %v", name, got, err)
		}
	}
	for text, want := range map[string]string{
		"no": "no JSON", `{"n": 1}`: `no "items"`, `{"n": 1.5, "items": []}`: "type integer",
		`{"n": 1, "items": [{"kind": "c"}]}`: "items[0].kind should be one of", `{"n": 1, "items": {}}`: "type array", `{"n": 1, "items": [`: "no JSON",
	} {
		if _, err := findJSON(text, schema); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", text, err, want)
		}
	}
}

// fake puts a script called name on the PATH that logs its arguments and stdin.
func fake(t *testing.T, name, script string) (logged func() string) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$@\" >> '"+dir+"/log'\ncat >> '"+dir+"/log'\n"+script), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return func() string { b, _ := os.ReadFile(filepath.Join(dir, "log")); return string(b) }
}

func TestCommand(t *testing.T) {
	logged := fake(t, "mytool", `if grep -q "not usable" "$(dirname "$0")/log"; then echo '{"n": 2, "items": []}'; else echo "sorry"; fi`)
	a, _ := New("claude", "mytool --quiet", "", nil)
	out, err := a.Run(t.Context(), Request{System: "Be brief.", Prompt: "Count.", Schema: schema, Dir: t.TempDir()})
	if err != nil || string(out) != `{"n": 2, "items": []}` {
		t.Errorf("got %s, %v", out, err)
	}
	if got := logged(); strings.Count(got, "--quiet") != 2 || !strings.Contains(got, "Be brief.\n\nCount.") || !strings.Contains(got, `"enum"`) {
		t.Errorf("the command got:\n%s", got)
	}
	if _, err := a.Run(t.Context(), Request{Schema: schema, MCPConfig: "{}"}); !errors.Is(err, ErrNoBrowser) {
		t.Errorf("a UI test: %v", err)
	}
	if _, err := New("hal", "", "", nil); err == nil {
		t.Error("an unknown agent should fail")
	}
}

func TestPi(t *testing.T) {
	logged := fake(t, "pi", `cat <<'X'
{"type":"message_end","message":{"role":"user","content":"hi"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"text","text":"Let me look"}]}}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","thinking":"x"},{"type":"text","text":"{\"n\":3,\"items\":[]}"}]}}
X`)
	p := &Pi{"m"}
	out, err := p.Run(t.Context(), Request{System: "s", Prompt: "p", Schema: schema, Dir: t.TempDir(), ReadFiles: true})
	if err != nil || string(out) != `{"n":3,"items":[]}` {
		t.Errorf("got %s, %v", out, err)
	}
	if got := logged(); !strings.Contains(got, "--tools read,grep,find,ls") || !strings.Contains(got, "--no-approve") || !strings.Contains(got, "--model m") {
		t.Errorf("args:\n%s", got)
	}
	if args, _ := p.args(Request{}); !strings.Contains(strings.Join(args, " "), "--no-tools") {
		t.Errorf("without files it should have no tools: %q", args)
	}
	dir := t.TempDir()
	args, err := p.args(Request{Dir: dir, ReadFiles: true, MCPConfig: `{"mcpServers":{"playwright":{"command":"npx"}}}`, AllowTools: []string{"mcp__playwright"}})
	b, _ := os.ReadFile(filepath.Join(dir, ".pi", "mcp.json"))
	if err != nil || !strings.HasSuffix(strings.Join(args, " "), "ls,mcp__playwright__*") || !strings.Contains(string(b), `"command":"npx"`) {
		t.Errorf("UI test: %q, %s, %v", args, b, err)
	}
	if _, err := lastMessage([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"no key"}}`)); err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("err = %v", err)
	}
}

func TestCodex(t *testing.T) {
	logged := fake(t, "codex", `while [ $# -gt 0 ]; do case "$1" in --output-last-message) out=$2;; --output-schema) cat "$2" >> "$(dirname "$0")/log";; esac; shift; done
echo '{"n":4,"note":null,"items":[]}' > "$out"`)
	out, err := (&Codex{}).Run(t.Context(), Request{System: "s", Prompt: "p", Schema: schema, Dir: t.TempDir(), ReadFiles: true})
	if err != nil || string(out) != `{"items":[],"n":4}` {
		t.Errorf("got %s, %v", out, err)
	}
	got := logged()
	i := strings.Index(got, `{"additionalProperties"`)
	var s struct {
		Required             []string
		AdditionalProperties *bool
		Properties           map[string]struct{ Type any }
	}
	if err := json.Unmarshal([]byte(got[i:]), &s); err != nil || len(s.Required) != 3 || s.AdditionalProperties == nil || *s.AdditionalProperties {
		t.Errorf("schema: %v, %+v", err, s)
	}
	if note, _ := json.Marshal(s.Properties["note"].Type); string(note) != `["string","null"]` {
		t.Errorf("an optional property has type %s", note)
	}
	if !strings.Contains(got, "--sandbox read-only") {
		t.Errorf("args:\n%s", got)
	}
}
