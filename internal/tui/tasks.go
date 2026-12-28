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

// Your tasks on a kanban board and, behind t, your habits.

// taskIndex is the "comment" editedMsg uses for a task.
const taskIndex = -3

var columnNames = map[tasks.Status]string{"todo": "To do", "doing": "Doing", "done": "Done"}

type tasksModel struct {
	columns [3][]tasks.Card
	limit   int
	column  int    // the selected one
	cursor  string // ID of the selected card

	showHabits bool
	habits     []tasks.Habit
	habit      string // ID of the selected habit
	daysAgo    int    // the selected day

	input    textinput.Model // a new task or habit, or a habit's new name
	renaming string          // ID of the habit whose name is typed
	confirm  func()          // what y does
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
	t.limit, t.habits = m.Tasks.Limit(), m.Tasks.Habits()
}

// index is the selected card's position in its column; the first if it's gone.
func (t *tasksModel) index() int {
	return max(0, slices.IndexFunc(t.columns[t.column], func(c tasks.Card) bool { return c.ID == t.cursor }))
}

func (t *tasksModel) habitIndex() int {
	return max(0, slices.IndexFunc(t.habits, func(h tasks.Habit) bool { return h.ID == t.habit }))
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
	case "t":
		t.showHabits = !t.showHabits
		return nil
	case "n":
		t.input.Prompt, t.input.Placeholder = "New task: ", "enter adds it, esc cancels"
		if t.showHabits {
			t.input.Prompt = "New habit: "
		}
		t.input.SetValue("")
		return t.input.Focus()
	}
	if t.showHabits {
		return m.habitsKey(k)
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
		if url := linkRE.FindString(c.Title + "\n" + c.Notes); url != "" {
			return openBrowser(url)
		}
		m.status = "this task has no link"
		return nil
	}
	t.cursor = cards[move(k.String(), i, len(cards), 5)].ID
	return nil
}

var linkRE = regexp.MustCompile(`https?://[^\s<>()"']+`)

func (m *model) tasksInput(k tea.KeyPressMsg) tea.Cmd {
	t := &m.tasks
	switch k.String() {
	case "esc":
		t.renaming = ""
		t.input.Blur()
	case "enter":
		id := t.renaming
		t.renaming = ""
		t.input.Blur()
		text := oneLine(t.input.Value())
		switch {
		case text == "":
		case id != "":
			if err := m.Tasks.RenameHabit(id, text); err != nil {
				m.fail(err)
			}
		case t.showHabits:
			t.habit = m.Tasks.AddHabit(text)
		default:
			t.column, t.cursor = 0, m.Tasks.Add(text)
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
	if t.showHabits {
		body, keys = m.habitsView()
		return head, body, keys
	}
	line := faint.Render("t habits")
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

func (m *model) habitsKey(k tea.KeyPressMsg) tea.Cmd {
	t := &m.tasks
	switch k.String() {
	case "esc":
		t.showHabits = false
		return nil
	case "h", "left":
		t.daysAgo = min(t.daysAgo+1, 6)
		return nil
	case "l", "right":
		t.daysAgo = max(0, t.daysAgo-1)
		return nil
	}
	if len(t.habits) == 0 {
		return nil
	}
	i := t.habitIndex()
	h := t.habits[i]
	t.habit = h.ID
	switch k.String() {
	case "space":
		if err := m.Tasks.ToggleHabit(h.ID, tasks.Day(time.Now().AddDate(0, 0, -t.daysAgo))); err != nil {
			m.fail(err)
		}
		return nil
	case "enter", "e":
		t.renaming, t.input.Prompt = h.ID, "Name: "
		t.input.SetValue(h.Name)
		t.input.CursorEnd()
		return t.input.Focus()
	case "d":
		return m.ask(fmt.Sprintf("Delete the habit %q and its history for good?", oneLine(h.Name)), func() { m.Tasks.DeleteHabit(h.ID) })
	}
	t.habit = t.habits[move(k.String(), i, len(t.habits), 5)].ID
	return nil
}

func (m *model) habitsView() (body, keys string) {
	t, now := &m.tasks, time.Now()
	done := 0
	for _, h := range t.habits {
		if slices.Contains(h.Days, tasks.Day(now)) {
			done++
		}
	}
	line := faint.Render(fmt.Sprintf("Habits · %d of %d done today · t tasks", done, len(t.habits)))
	if t.input.Focused() {
		line = t.input.View()
	}
	keys = "n new · space tick the day · h/l day · e rename · d delete · t tasks · tab next view · ? all keys · q quit"
	if len(t.habits) == 0 {
		return line + "\n\n" + faint.Render("No habits yet: n adds one. Start with one small thing."), keys
	}

	// The name, a week of five cells a day, and the streak.
	name := max(8, min(40, m.width-2-7*5-16))
	weekdays, dates := strings.Repeat(" ", name+2), strings.Repeat(" ", name+2)
	for ago := 6; ago >= 0; ago-- {
		d, style := now.AddDate(0, 0, -ago), faint
		if ago == t.daysAgo {
			style = blue.Bold(true)
		}
		weekdays += style.Render(fmt.Sprintf("%-5s", d.Format("Mon")))
		dates += style.Render(fmt.Sprintf("%-5d", d.Day()))
	}
	lines := []string{line, "", weekdays, dates}
	sel, rows := t.habitIndex(), max(1, m.bodyHeight()-len(lines))
	top := scrollTo(0, sel, rows, len(t.habits))
	for i := top; i < min(top+rows, len(t.habits)); i++ {
		h := t.habits[i]
		bar, title := "  ", ansi.Truncate(oneLine(h.Name), name-1, "…")
		pad := strings.Repeat(" ", max(0, name-ansi.StringWidth(title)))
		if i == sel {
			bar, title = blue.Render("▌ "), bold.Render(title)
		}
		row := bar + title + pad
		for ago := 6; ago >= 0; ago-- {
			mark, style := " · ", faint
			if slices.Contains(h.Days, tasks.Day(now.AddDate(0, 0, -ago))) {
				mark, style = " ✓ ", green.Bold(true)
			}
			if i == sel && ago == t.daysAgo {
				mark = "[" + strings.TrimSpace(mark) + "]"
			}
			row += style.Render(mark) + "  "
		}
		if n := h.Streak(now); n > 0 {
			row += green.Render(plural(n, "day") + " in a row")
		} else {
			row += faint.Render("no streak yet")
		}
		lines = append(lines, row)
	}
	return strings.Join(lines, "\n"), keys
}
