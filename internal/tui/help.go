package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// The list of keyboard shortcuts, opened with ?. README.md has the same list;
// a test compares them.

type shortcut struct{ keys, does string }

var shortcuts = []struct {
	title string
	keys  []shortcut
}{
	{"Everywhere", []shortcut{
		{"?", "show this list"},
		{"j / k, ↓ / ↑", "move or scroll down / up"},
		{"ctrl+d / ctrl+u", "half a page down / up"},
		{"g / G", "to the start / end"},
		{"o", "open in the browser"},
		{"esc, h, ←", "go back"},
		{"q, ctrl+c", "quit"},
	}},
	{"Lists", []shortcut{
		{"tab, 1 to 5", "switch between Queue, Tasks, To review, To test and My PRs"},
		{"enter, l, →", "open the PR or issue"},
		{"r", "refresh from GitHub (also happens every minute)"},
		{"T", "add the PR or issue to your tasks, also when it is open"},
	}},
	{"Queue", []shortcut{
		{"enter, l, →", "open it where you can act on it"},
		{"z", "hide it until tomorrow, or until there is another reason"},
		{"Z", "show what you hid"},
		{"space", "start or finish the selected task"},
	}},
	{"Tasks", []shortcut{
		{"n", "add a task"},
		{"h / l, ← / →", "go to the column on the left / right"},
		{"space", "start the task, then finish it"},
		{"H / L", "move the task a column left / right"},
		{"J / K", "move the task down / up in its column"},
		{"enter, e", "edit its title, due date and notes in your $EDITOR"},
		{"o", "open its PR or issue, or the first link in it"},
		{"d", "delete the task (asks first)"},
		{"D", "delete all finished tasks (asks first)"},
		{"+ / -", "raise / lower the limit of tasks in Doing"},
	}},
	{"To review", []shortcut{
		{"/", "filter as you type; enter searches GitHub, esc clears"},
		{"t", "show all, my team's or approved PRs"},
		{"s", "sort by last update or creation"},
	}},
	{"A review", []shortcut{
		{"space", "tick or untick the comment"},
		{"e", "edit the comment in your $EDITOR"},
		{"p", "post this comment now (asks first)"},
		{"S", "submit the ticked comments as one review"},
		{"d", "show the diff at this comment"},
		{"u", "the UI test of this PR"},
		{"x", "show or hide findings the challenger refuted"},
		{"n", "after new commits: check your earlier findings, review only what is new"},
		{"R", "review everything again (asks first)"},
	}},
	{"Submitting a review", []shortcut{
		{"c / a / x", "comment / approve / request changes"},
		{"e", "edit the summary"},
		{"enter", "submit"},
	}},
	{"The diff", []shortcut{
		{"n / N", "next / previous file"},
	}},
	{"One of my PRs", []shortcut{
		{"m", "add it to the merge queue, or take it out (asks first)"},
		{"a", "have the agent prepare answers and changes for its review threads"},
		{"f", "have the agent look into its failed checks"},
		{"c", "merge its base branch; the agent resolves the conflicts"},
		{"y / d / n", "then: push the merge / see the changes / drop it"},
		{"v", "have the agent review it (nothing is posted)"},
		{"u", "the UI test of this PR"},
		{"r", "refresh"},
	}},
	{"What the agent prepared for my PR", []shortcut{
		{"space", "tick or untick a thread: its reply and its changes"},
		{"e", "edit the reply in your $EDITOR"},
		{"d", "see the ticked changes as one commit"},
		{"s", "resolve the threads too, or not"},
		{"p", "send: push the changes, post the replies, or run flaky checks again (asks first)"},
		{"R", "have the agent start over"},
	}},
	{"A UI test", []shortcut{
		{"b", "check out the code to test (asks first)"},
		{"t", "have the agent test it on the local stack (asks first)"},
		{"x", "stop the test (asks first)"},
		{"v, enter", "open the HTML report with the screenshots"},
		{"e", "edit the comment for the issue in your $EDITOR"},
		{"p", "post the comment: ticks the ACs, m moves the issue on (asks first)"},
		{"r", "check the PRs and the checkout again"},
	}},
}

func (m *model) helpKey(k tea.KeyPressMsg) tea.Cmd {
	switch k.String() {
	case "?", "esc", "enter", "h", "left":
		m.screen = m.before
	default:
		n := len(strings.Split(helpText(), "\n"))
		m.helpTop = move(k.String(), m.helpTop, max(1, n-m.bodyHeight()+1), m.bodyHeight()/2)
	}
	return nil
}

func (m *model) helpView() (head, body, keys string) {
	lines := strings.Split(helpText(), "\n")
	m.helpTop = max(0, min(m.helpTop, len(lines)-m.bodyHeight()))
	return bold.Render("Keyboard shortcuts"), strings.Join(lines[m.helpTop:], "\n"), "j/k scroll · esc back"
}

func helpText() string {
	var b strings.Builder
	for i, s := range shortcuts {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(bold.Render(s.title))
		for _, k := range s.keys {
			b.WriteString("\n  " + cyan.Render(fmt.Sprintf("%-18s", k.keys)) + "  " + k.does)
		}
	}
	return b.String()
}
