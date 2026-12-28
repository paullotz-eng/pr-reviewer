package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"pr-reviewer/internal/github"
)

// A PR's diff, opened at the line a comment is about.

type diffModel struct {
	key     string
	pr      github.PR
	file    string // to jump to once loaded, "" = the top
	line    int
	loading bool
	err     error
	lines   []diffLine
	rows    []diffRow // lines, wrapped to the screen
	top     int       // first row shown
}

type diffLine struct {
	text string
	file string // the file it belongs to
	n    int    // line number in the new version, 0 if it has none
	kind byte   // '+', '-', '@', 'f' (starts a file), 'h' (more of its header) or ' '
}

type diffRow struct {
	line int // index in lines
	text string
}

var hunkRE = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parseDiff reads a unified diff. It counts each hunk's lines, so a removed
// line that starts with "--" isn't taken for a file header.
func parseDiff(text string) []diffLine {
	var lines []diffLine
	file, n, oldLeft, newLeft := "", 0, 0, 0
	size := func(s string) int {
		if s == "" {
			return 1
		}
		v, _ := strconv.Atoi(s)
		return v
	}
	for _, raw := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		l := diffLine{text: clean(strings.TrimSuffix(raw, "\r")), kind: ' '}
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(raw, "+"):
				l.kind, l.n = '+', n
				n, newLeft = n+1, newLeft-1
			case strings.HasPrefix(raw, "-"):
				l.kind = '-'
				oldLeft--
			case strings.HasPrefix(raw, `\`): // "\ No newline at end of file"
			default:
				l.n = n
				n, oldLeft, newLeft = n+1, oldLeft-1, newLeft-1
			}
		} else if m := hunkRE.FindStringSubmatch(raw); m != nil {
			l.kind = '@'
			n, _ = strconv.Atoi(m[2])
			oldLeft, newLeft = size(m[1]), size(m[3])
		} else if strings.HasPrefix(raw, "diff --git ") {
			l.kind = 'f'
			_, file, _ = strings.Cut(l.text, " b/")
		} else {
			l.kind = 'h'
			if name, ok := strings.CutPrefix(l.text, "+++ b/"); ok {
				file = name
			}
		}
		l.file = file
		lines = append(lines, l)
	}
	// "+++" names the file for sure, but comes after its first lines.
	for i := len(lines) - 2; i >= 0; i-- {
		if k := lines[i].kind; k == 'f' || k == 'h' {
			if next := lines[i+1]; next.kind != 'f' {
				lines[i].file = next.file
			}
		}
	}
	return lines
}

// find is the index of a file's line, or of the nearest one before it that the
// diff has, or of the file's start; -1 if the file isn't in the diff.
func find(lines []diffLine, file string, line int) int {
	at := -1
	for i, l := range lines {
		if l.file == file && (at < 0 || l.n > 0 && l.n <= line) {
			at = i
		}
	}
	return at
}

func (d *diffModel) wrap(width int) {
	d.rows = nil
	for i, l := range d.lines {
		for _, part := range strings.Split(ansi.Hardwrap(l.text, max(10, width-7), true), "\n") {
			d.rows = append(d.rows, diffRow{i, part})
		}
	}
}

// rowOf is the first row of a line.
func (d *diffModel) rowOf(line int) int {
	for i, r := range d.rows {
		if r.line == line {
			return i
		}
	}
	return 0
}

func (d *diffModel) got(msg diffMsg, width, height int) {
	d.loading, d.err = false, msg.err
	if msg.err != nil {
		return
	}
	d.lines = parseDiff(msg.text)
	d.wrap(width)
	if d.file != "" {
		if i := find(d.lines, d.file, d.line); i >= 0 {
			d.top = max(0, d.rowOf(i)-height/3)
		}
	}
}

// openDiff shows the PR's diff at the selected comment.
func (m *model) openDiff() tea.Cmd {
	r := m.open
	m.diff = diffModel{key: r.pr.Key(), pr: r.pr, loading: true}
	if c := r.selected(); c != nil {
		m.diff.file, m.diff.line = c.File, c.Line
	}
	m.screen = diffScreen
	return m.loadDiff(r.pr)
}

func (m *model) diffKey(k tea.KeyPressMsg) tea.Cmd {
	d, h := &m.diff, m.bodyHeight()
	switch k.String() {
	case "esc", "h", "left", "d":
		m.screen = reviewScreen
		return nil
	case "j", "down":
		d.top++
	case "k", "up":
		d.top--
	case "ctrl+d", "pgdown", "space":
		d.top += h / 2
	case "ctrl+u", "pgup":
		d.top -= h / 2
	case "g", "home":
		d.top = 0
	case "G", "end":
		d.top = len(d.rows)
	case "n", "N":
		d.nextFile(k.String() == "n")
	case "o":
		return openBrowser(d.pr.URL + "/files")
	}
	d.top = max(0, min(d.top, len(d.rows)-h))
	return nil
}

// nextFile scrolls to the next (or previous) file.
func (d *diffModel) nextFile(forward bool) {
	to := -1
	for i, r := range d.rows {
		if d.lines[r.line].kind != 'f' {
			continue
		}
		if forward && i > d.top {
			to = i
			break
		}
		if !forward && i < d.top {
			to = i
		}
	}
	if to >= 0 {
		d.top = to
	}
}

func (m *model) diffView() (head, body, keys string) {
	d := &m.diff
	keys = "j/k scroll · n/N next/previous file · o browser · esc back"
	head = bold.Render("Diff") + faint.Render(" "+d.key)
	switch {
	case d.loading:
		return head, m.spinner() + " Loading the diff…", keys
	case d.err != nil:
		return head, red.Render(wrap(clean(d.err.Error()), m.width)), keys
	}
	// A comment's line is marked, if the diff has exactly that one.
	mark := find(d.lines, d.file, d.line)
	if mark >= 0 && (d.line == 0 || d.lines[mark].n != d.line) {
		mark = -1
	}
	top := max(0, min(d.top, len(d.rows)-m.bodyHeight()))
	var out []string
	for i := top; i < min(top+m.bodyHeight(), len(d.rows)); i++ {
		r := d.rows[i]
		l := d.lines[r.line]
		style := map[byte]func(...string) string{
			'+': green.Render, '-': red.Render, '@': cyan.Render, 'f': bold.Render, 'h': faint.Render,
		}[l.kind]
		if style == nil {
			style = plain.Render
		}
		gutter := "      "
		if l.n > 0 && (i == 0 || d.rows[i-1].line != r.line) {
			gutter = fmt.Sprintf("%5d ", l.n)
		}
		bar := " "
		if r.line == mark {
			bar = yellow.Render("▌")
		}
		out = append(out, bar+faint.Render(gutter)+style(r.text))
	}
	if len(d.rows) > 0 {
		head = spread(m.width, head+faint.Render(" · ")+d.lines[d.rows[top].line].file,
			faint.Render(fmt.Sprintf("%d%%", 100*min(top+m.bodyHeight(), len(d.rows))/len(d.rows))))
	}
	return head, strings.Join(out, "\n"), keys
}
