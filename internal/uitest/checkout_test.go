package uitest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckout(t *testing.T) {
	tmp := t.TempDir()
	sh := func(script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = tmp
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	sh(`git init -q --bare -b main origin; git clone -q origin work 2>/dev/null; cd work; git checkout -q -b main; echo 1 > a; git add a; git commit -qm one
		git push -q origin main; git remote set-head origin main; git clone -q ../origin ../other; cd ../other; echo 2 > a; git commit -qam two; git push -q origin main
		cd ../work; git checkout -q -b mine`)
	tester := &Tester{opts: Options{Dir: filepath.Join(tmp, "work")}, repo: "acme/shop", shots: t.TempDir()}

	os.WriteFile(filepath.Join(tmp, "work", "a"), []byte("my work"), 0o644)
	if _, err := tester.Checkout(t.Context(), "acme/shop", 1, true); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Errorf("with uncommitted changes: %v", err)
	}
	if got := sh("cat work/a; git -C work branch --show-current"); got != "my workmine" {
		t.Errorf("the checkout was touched: %q", got)
	}
	sh("cd work; git checkout -q a")
	if now, err := tester.Checkout(t.Context(), "acme/shop", 1, true); err != nil || !strings.HasPrefix(now, "main ") || !strings.HasSuffix(now, " two") {
		t.Errorf("got %q, %v", now, err)
	}
}
