package tui

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The terminal's own 16 colours, so it follows your theme.
var (
	plain  = lipgloss.NewStyle()
	bold   = plain.Bold(true)
	faint  = plain.Faint(true)
	red    = plain.Foreground(lipgloss.Color("1"))
	green  = plain.Foreground(lipgloss.Color("2"))
	yellow = plain.Foreground(lipgloss.Color("3"))
	blue   = plain.Foreground(lipgloss.Color("4"))
	purple = plain.Foreground(lipgloss.Color("5"))
	cyan   = plain.Foreground(lipgloss.Color("6"))
)

func statusStyle(kind string) lipgloss.Style {
	switch kind {
	case "blocking":
		return red
	case "":
		return faint
	case "clean", "posted", "good":
		return green
	case "running", "warn":
		return yellow
	}
	return cyan
}

func labelStyle(label string) lipgloss.Style {
	switch label {
	case "issue":
		return red
	case "suggestion":
		return blue
	case "question", "todo":
		return purple
	case "nitpick", "chore":
		return yellow
	case "praise":
		return green
	}
	return cyan
}

// clean makes text from GitHub or Claude safe to print: a PR's title or diff
// could hold escape sequences that rewrite the screen or the clipboard.
func clean(s string) string {
	s = strings.ReplaceAll(ansi.Strip(s), "\t", "    ")
	return strings.Map(func(r rune) rune {
		// Format characters include the bidirectional overrides that make code
		// read differently than it runs. The joiner is part of emoji.
		if r != '\n' && r != '\u200d' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
}

func oneLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

// wrap breaks text at words to fit width.
func wrap(s string, width int) string { return ansi.Wrap(s, max(width, 10), "/") }

// indent puts prefix before every line.
func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

var (
	badgeRE = regexp.MustCompile(`\[!\[([^\]]*)\]\([^)]*\)\]\([^)]*\)`)
	codeRE  = regexp.MustCompile("`[^`\n]+`")
)

// prose styles a comment for reading: a badge becomes its text and code is
// coloured. It wraps first, as code can break over lines.
func prose(s string, width int) string {
	s = badgeRE.ReplaceAllString(clean(strings.TrimSpace(s)), "$1:")
	return codeRE.ReplaceAllStringFunc(wrap(s, width), func(c string) string { return cyan.Render(c) })
}

// frame puts the header, body and footer on a screen of exactly this size.
func frame(width, height int, head, body, foot string) string {
	rule := faint.Render(strings.Repeat("─", width))
	lines := strings.Split(body, "\n")
	n := height - 3 - strings.Count(foot, "\n")
	for len(lines) < n {
		lines = append(lines, "")
	}
	lines = append(append([]string{head, rule}, lines[:n]...), strings.Split(foot, "\n")...)
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, width, "…")
	}
	return strings.Join(lines, "\n")
}

// spread puts right at the end of the line, if there is room.
func spread(width int, left, right string) string {
	gap := width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 2 {
		return left
	}
	return left + strings.Repeat(" ", gap) + right
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// ago says how long ago t was, like "5m ago".
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	}
	return "just now"
}
