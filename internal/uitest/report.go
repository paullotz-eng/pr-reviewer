package uitest

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"errors"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The report as one HTML file: every check with what was expected and seen,
// and its screenshots. The images are in the file, so it can be sent around.

//go:embed report.html
var reportHTML string

var reportTemplate = template.Must(template.New("report").Funcs(template.FuncMap{
	"prose": prose,
	"short": func(sha string) string { return sha[:min(7, len(sha))] },
	"result": func(r string) string {
		return map[string]string{"pass": "passed", "fail": "failed", "not_run": "not run"}[r]
	},
}).Parse(reportHTML))

type reportView struct {
	*Result
	Key, Link string
	Checks    []Check // failed first, then not run, then passed
	Counts    map[string]int
	Text      string // the comment for the issue, as posted if it was
}

// Report writes the last test of a PR or issue as report.html next to its
// screenshots, and returns its path.
func (t *Tester) Report(key string) (string, error) {
	if t == nil {
		return "", errors.New("UI tests are off")
	}
	res, _, _ := t.Get(key)
	if res == nil {
		return "", errors.New("there is no test report yet")
	}
	return res.writeReport(key)
}

func (r *Result) writeReport(key string) (string, error) {
	repo, n, _ := strings.Cut(key, "#")
	v := reportView{
		Result: r, Key: key, Checks: r.Sorted(), Counts: r.Counts(), Text: or(r.Posted, r.Markdown()),
		Link: "https://github.com/" + repo + "/issues/" + n, // GitHub sends a PR's number on to the PR
	}
	var b bytes.Buffer
	if err := reportTemplate.Execute(&b, v); err != nil {
		return "", err
	}
	if err := os.MkdirAll(r.Output, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(r.Output, "report.html")
	return path, os.WriteFile(path, b.Bytes(), 0o600)
}

// Image is a screenshot as a data: URL, or "" if the file is gone or isn't an
// image.
func (v reportView) Image(name string) template.URL {
	path := v.Screenshot(name)
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		log.Printf("report of %s: %v", v.Key, err)
		return ""
	}
	mime := http.DetectContentType(b)
	if !strings.HasPrefix(mime, "image/") {
		return ""
	}
	return template.URL("data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b))
}

// Counts is how many checks passed, failed and didn't run, by result.
func (r *Result) Counts() map[string]int {
	counts := map[string]int{}
	for _, c := range r.Checks {
		counts[c.Result]++
	}
	return counts
}

// Sorted is the checks, failed first, then not run, then passed.
func (r *Result) Sorted() []Check {
	order := map[string]int{"fail": 0, "not_run": 1, "pass": 2}
	checks := slices.Clone(r.Checks)
	slices.SortStableFunc(checks, func(a, b Check) int { return order[a.Result] - order[b.Result] })
	return checks
}

var (
	codeSpan = regexp.MustCompile("`([^`\n]+)`")
	boldSpan = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
)

// prose escapes text and shows its `code` and **bold**.
func prose(s string) template.HTML {
	s = template.HTMLEscapeString(strings.TrimSpace(s))
	s = codeSpan.ReplaceAllString(s, "<code>$1</code>")
	return template.HTML(boldSpan.ReplaceAllString(s, "<b>$1</b>"))
}

// writeFinished writes the report of a test that just ended.
func (r *Result) writeFinished(key string) {
	if len(r.Checks) == 0 {
		return
	}
	if _, err := r.writeReport(key); err != nil {
		log.Printf("writing the report of %s: %v", key, err)
	}
}
