package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"pr-reviewer/internal/tasks"
)

// Your tasks on a kanban board.

// taskIndex is the "comment" editedMsg uses for a task.
const taskIndex = -3

var columnNames = map[tasks.Status]string{"todo": "To do", "doing": "Doing", "done": "Done"}

type tasksModel struct {
	columns [3][]tasks.Card
	limit   int
	column  int    // the selected one
	cursor  string // ID of the selected card

	input   textinput.Model // a new task
	confirm func()          // what y does
}

func newTasksModel() tasksModel {
	in := textinput.New()
	in.CharLimit = 200
	return tasksModel{input: in}
}

func (m *model) loadTasks() {
	t := &m.tasks
	for i, s := range tasks.Statuses {
		t.columns[i] = m.Tasks.Column(s)
	}
	t.limit = m.Tasks.Limit()
	m.queue.hidden = m.Hidden.Today(time.Now())
}

// index is the selected card's position in its column; the first if it's gone.
func (t *tasksModel) index() int {
	return max(0, slices.IndexFunc(t.columns[t.column], func(c tasks.Card) bool { return c.ID == t.cursor }))
}

func (m *model) ask(question string, do func()) tea.Cmd {
	m.status, m.tasks.confirm = question+"  y yes · n cancel", do
	return nil
}

func (m *model) tasksKey(k tea.KeyPressMsg) tea.Cmd {
	t := &m.tasks
	defer m.loadTasks()
	if do := t.confirm; do != nil {
		if t.confirm = nil; k.String() == "y" {
			do()
		}
		return nil
	}
	if t.input.Focused() {
		return m.tasksInput(k)
	}
	switch k.String() {
	case "n":
		t.input.Prompt, t.input.Placeholder = "New task: ", "enter adds it, esc cancels"
		t.input.SetValue("")
		return t.input.Focus()
	}
	switch k.String() {
	case "h", "left":
		t.column = max(0, t.column-1)
		return nil
	case "l", "right":
		t.column = min(t.column+1, len(t.columns)-1)
		return nil
	case "+", "=":
		m.Tasks.SetLimit(t.limit + 1)
		return nil
	case "-":
		m.Tasks.SetLimit(t.limit - 1)
		return nil
	case "D":
		if n := len(t.columns[2]); n > 0 {
			return m.ask(fmt.Sprintf("Delete %s for good?", plural(n, "finished task")), m.Tasks.ClearDone)
		}
		return nil
	}
	cards := t.columns[t.column]
	if len(cards) == 0 {
		return nil
	}
	i := t.index()
	c := cards[i]
	t.cursor = c.ID
	// to moves the card, and the cursor with it.
	to := func(column, index int) tea.Cmd {
		if column < 0 || column >= len(t.columns) {
			return nil
		}
		if err := m.Tasks.Move(c.ID, tasks.Statuses[column], index); err != nil {
			m.fail(err)
			return nil
		}
		t.column = column
		return nil
	}
	switch k.String() {
	case "space", "L", "shift+right":
		return to(t.column+1, 0)
	case "H", "shift+left":
		return to(t.column-1, 0)
	case "J", "shift+down":
		return to(t.column, i+1)
	case "K", "shift+up":
		return to(t.column, max(0, i-1))
	case "enter", "e":
		return edit(c.ID, taskIndex, c.Text())
	case "d":
		return m.ask(fmt.Sprintf("Delete %q for good?", oneLine(c.Title)), func() { m.Tasks.Delete(c.ID) })
	case "o":
		if url := taskURL(c); url != "" {
			return openBrowser(url)
		}
		m.status = "this task has no link"
		return nil
	}
	t.cursor = cards[move(k.String(), i, len(cards), 5)].ID
	return nil
}

// taskURL is the page of the task's PR or issue, or the first link in it.
func taskURL(c tasks.Card) string {
	if c.URL != "" {
		return c.URL
	}
	return linkRE.FindString(c.Title + "\n" + c.Notes)
}

var linkRE = regexp.MustCompile(`https?://[^\s<>()"']+`)

func (m *model) tasksInput(k tea.KeyPressMsg) tea.Cmd {
	t := &m.tasks
	switch k.String() {
	case "esc":
		t.input.Blur()
	case "enter":
		t.input.Blur()
		if title := oneLine(t.input.Value()); title != "" {
			t.column, t.cursor = 0, m.Tasks.Add(title)
		}
	default:
		var cmd tea.Cmd
		t.input, cmd = t.input.Update(k)
		return cmd
	}
	return nil
}

func (m *model) gotTask(msg editedMsg) {
	err := msg.err
	if err == nil {
		err = m.Tasks.Edit(msg.key, msg.text, time.Now())
	}
	if err != nil {
		m.fail(err)
	}
	m.loadTasks()
}

func (m *model) tasksView() (head, body, keys string) {
	t := &m.tasks
	head = spread(m.width, m.menu(), faint.Render(m.usage()))
	line := "" // where you type a new task
	if t.input.Focused() {
		line = t.input.View()
	}
	// Side by side, or only the selected column if they'd be too narrow.
	shown, width := []int{0, 1, 2}, (m.width-4)/3
	if width < 18 {
		shown, width = []int{t.column}, m.width
	}
	rows := m.bodyHeight() - 1
	var columns [][]string
	for _, i := range shown {
		columns = append(columns, m.taskColumn(i, width, rows))
	}
	lines := []string{line}
	for r := range rows {
		var b strings.Builder
		for i, col := range columns {
			cell := ""
			if r < len(col) {
				cell = ansi.Truncate(col[r], width, "…")
			}
			b.WriteString(cell)
			if i < len(columns)-1 {
				b.WriteString(strings.Repeat(" ", width+2-ansi.StringWidth(cell)))
			}
		}
		lines = append(lines, b.String())
	}
	next := []string{"space start", "space finish", "H back to doing"}[t.column]
	return head, strings.Join(lines, "\n"), "n new · " + next + " · enter edit · H/L move · J/K reorder · d delete · tab next view · ? all keys · q quit"
}

// taskColumn draws a column in at most rows lines, with the selected card in view.
func (m *model) taskColumn(i, width, rows int) []string {
	t := &m.tasks
	cards, status := t.columns[i], tasks.Statuses[i]
	style := map[tasks.Status]func(...string) string{"todo": bold.Render, "doing": yellow.Bold(true).Render, "done": green.Bold(true).Render}[status]
	title, count := columnNames[status], faint.Render(fmt.Sprint(len(cards)))
	if status == "doing" {
		count = fmt.Sprintf("%d of %d", len(cards), t.limit)
		if len(cards) >= t.limit {
			count = red.Render(count)
		} else {
			count = faint.Render(count)
		}
	}
	rule := faint.Render(strings.Repeat("─", width))
	if i == t.column {
		title, rule = "▸ "+title, blue.Render(strings.Repeat("━", width))
	}
	head := []string{spread(width, style(title), count), rule}

	var lines []string
	from, to := 0, 0 // the selected card's lines
	for n, c := range cards {
		selected := i == t.column && n == t.index()
		if selected {
			from = len(lines)
		}
		lines = append(lines, taskCard(c, width, selected)...)
		if selected {
			to = len(lines)
		}
		lines = append(lines, "")
	}
	if status == "doing" {
		for range t.limit - len(cards) {
			lines = append(lines, faint.Render("  ┄ free slot"), "")
		}
	} else if len(cards) == 0 {
		lines = append(lines, faint.Render(map[tasks.Status]string{"todo": "  Nothing waiting: n adds a task", "done": "  Finished tasks land here"}[status]))
	}
	rows = max(1, rows-len(head))
	top := min(max(0, to-rows), from)
	return append(head, lines[top:min(top+rows, len(lines))]...)
}

func taskCard(c tasks.Card, width int, selected bool) []string {
	title := wrap(oneLine(c.Title), width-2)
	bar, style := "  ", plain
	if c.Status == "done" {
		style = faint
	}
	if selected {
		bar, style = blue.Render("▌ "), bold
	}
	var lines []string
	add := func(text string, style func(...string) string) {
		for l := range strings.SplitSeq(text, "\n") {
			lines = append(lines, bar+style(l))
		}
	}
	add(title, style.Render)
	if notes := oneLine(c.Notes); notes != "" {
		short := strings.Split(wrap(notes, width-2), "\n")
		if len(short) > 2 {
			short = []string{short[0], ansi.Truncate(short[1], max(0, width-4), "") + "…"}
		}
		add(strings.Join(short, "\n"), faint.Render)
	}
	if c.Ref != "" {
		add(shortRef(c.Ref), cyan.Render)
	}
	today := tasks.Day(time.Now())
	switch {
	case c.Status == "done":
		if !c.Done.IsZero() {
			add("done "+c.Done.Local().Format("2 Jan"), green.Render)
		}
	case c.Due == "":
	case c.Due < today:
		add("overdue, "+shortDay(c.Due), red.Render)
	case c.Due == today:
		add("due today", yellow.Render)
	default:
		add("due "+shortDay(c.Due), faint.Render)
	}
	return lines
}

func shortDay(day string) string {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return clean(day)
	}
	return d.Format("2 Jan")
}
