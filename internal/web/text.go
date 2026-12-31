package web

import (
	"fmt"
	"html"
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"worklist/internal/review"
)

var funcs = template.FuncMap{
	"ago": ago, "prose": prose, "verdict": review.VerdictText, "tone": tone,
	"diffLink": func(path, file string, line int) string {
		return path + "/diff?" + url.Values{"file": {file}, "line": {strconv.Itoa(line)}}.Encode() + "#at"
	},
	"external": func(href string) bool { return strings.HasPrefix(href, "https://") },
}

func ago(t time.Time) string {
	switch d := time.Since(t); {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	}
	return "just now"
}

// shortRef drops the owner: "acme/shop#8" → "shop #8".
func shortRef(ref string) string {
	_, name, _ := strings.Cut(ref, "/")
	return strings.Replace(name, "#", " #", 1)
}

// tone is the colour for a status or readiness kind.
func tone(kind string) string {
	switch kind {
	case "good", "clean", "posted":
		return "good"
	case "warn", "comments":
		return "warn"
	case "blocking":
		return "bad"
	case "running":
		return "info"
	}
	return ""
}

var (
	htmlRE  = regexp.MustCompile(`(?s)<!--.*?-->|</?(?:img|sub|sup|details|summary|br|p|b|i|a|picture|source|h\d)\b[^>]*>`)
	imageRE = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	codeRE  = regexp.MustCompile("`([^`\n]+)`")
	boldRE  = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
)

// prose shows Markdown as far as comments need it: code blocks, code and bold.
// All text is escaped.
func prose(s string) template.HTML {
	var b strings.Builder
	for i, part := range strings.Split(s, "```") {
		if i%2 == 1 { // a code block, its first line names the language
			if _, code, ok := strings.Cut(part, "\n"); ok {
				part = code
			}
			b.WriteString("<pre>" + html.EscapeString(strings.TrimRight(part, "\n")) + "</pre>")
			continue
		}
		at := 0
		part = strings.Trim(part, "\n")
		text := func(t string) {
			t = html.EscapeString(imageRE.ReplaceAllString(htmlRE.ReplaceAllString(t, ""), "$1"))
			b.WriteString(boldRE.ReplaceAllString(t, "<strong>$1</strong>"))
		}
		for _, m := range codeRE.FindAllStringSubmatchIndex(part, -1) {
			text(part[at:m[0]])
			b.WriteString("<code>" + html.EscapeString(part[m[2]:m[3]]) + "</code>")
			at = m[1]
		}
		text(part[at:])
	}
	return template.HTML(b.String())
}

type diffFile struct {
	Name       string
	Added, Cut int
	Open       bool
	Lines      []diffLine
}

type diffLine struct {
	Kind string // add, del, hunk or ""
	No   int    // in the new file, 0 = none
	Text string
	At   bool // the line that was asked for
}

var hunkRE = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)`)

// parseDiff splits a unified diff by file. The file asked for is open, or all
// of them if the diff is short.
func parseDiff(diff, file string, line int) []*diffFile {
	var files []*diffFile
	var f *diffFile
	no, total, inHunk := 0, 0, false
	for l := range strings.SplitSeq(strings.TrimRight(diff, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			_, name, _ := strings.Cut(l, " b/")
			f, inHunk = &diffFile{Name: name}, false
			files = append(files, f)
		case f == nil:
		case strings.HasPrefix(l, "@@"):
			if m := hunkRE.FindStringSubmatch(l); m != nil {
				no, _ = strconv.Atoi(m[1])
			}
			inHunk = true
			f.Lines = append(f.Lines, diffLine{Kind: "hunk", Text: l})
		case !inHunk:
			if strings.HasPrefix(l, "rename from ") || strings.HasPrefix(l, "Binary files ") {
				f.Lines = append(f.Lines, diffLine{Kind: "hunk", Text: l})
			}
		case strings.HasPrefix(l, "-"):
			f.Cut++
			f.Lines = append(f.Lines, diffLine{Kind: "del", Text: l})
		case strings.HasPrefix(l, `\`):
		default:
			d := diffLine{No: no, Text: l, At: f.Name == file && no == line}
			if strings.HasPrefix(l, "+") {
				d.Kind = "add"
				f.Added++
			}
			f.Lines = append(f.Lines, d)
			no++
		}
		total++
	}
	for _, f := range files {
		f.Open = f.Name == file || file == "" && total < 400
	}
	return files
}
