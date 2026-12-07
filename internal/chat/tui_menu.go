package chat

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/exploreomni/omni-cli/internal/output"
)

const (
	// menuMaxRows caps the commands the menu shows at once.
	menuMaxRows = 8
	// menuMinTranscript is the transcript height the menu leaves in place.
	menuMinTranscript = 3
)

// menu lists the commands the input could become: those starting with what
// is typed, while the input is a lone "/word" still being written. It is
// empty once the word is followed by a space, or after Esc until the input
// changes.
func (m *tui) menu() []Command {
	value := m.input.Value()
	if !strings.HasPrefix(value, "/") || strings.ContainsAny(value, " \t\n") || value == m.menuClosed {
		return nil
	}
	var items []Command
	for _, c := range Commands {
		if strings.HasPrefix(c.Name, strings.ToLower(value)) {
			items = append(items, c)
		}
	}
	return items
}

// menuHeight is how many rows the menu takes: none when it is closed or the
// window is too short to hold it over a few rows of the conversation.
func (m *tui) menuHeight() int {
	room := m.height - m.input.Height() - 4 - m.bottomPad() - menuMinTranscript
	return max(min(len(m.menu()), menuMaxRows, room), 0)
}

// menuKey handles a key press while the menu is open, reporting false for a
// key the menu leaves to the input. Up and Down move the highlight, Tab
// writes the highlighted command into the input, Enter runs it, and Esc
// closes the menu.
func (m *tui) menuKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	items := m.menu()
	if len(items) == 0 || m.menuRows == 0 {
		return nil, false
	}
	sel := min(m.menuSel, len(items)-1)
	switch msg.String() {
	case "up":
		m.menuSel = (sel - 1 + len(items)) % len(items)
	case "down":
		m.menuSel = (sel + 1) % len(items)
	case "tab":
		m.setInput(items[sel].Name + " ")
	case "enter":
		m.setInput(items[sel].Name)
		return m.enter(), true
	case "esc":
		m.menuClosed = m.input.Value()
		m.fitInput()
	default:
		return nil, false
	}
	return nil, true
}

// menuView draws the menu's rows, scrolled to keep the highlight in view.
func (m *tui) menuView() []string {
	items := m.menu()
	if m.menuRows == 0 || len(items) == 0 {
		return nil
	}
	sel := min(m.menuSel, len(items)-1)
	first := max(sel-m.menuRows+1, 0)
	rows := make([]string, 0, m.menuRows)
	for i := first; i < len(items) && len(rows) < m.menuRows; i++ {
		usage := fmt.Sprintf("%-20s", items[i].Usage)
		desc := ansi.Truncate(items[i].Desc, max(m.width-len(usage)-2, 0), "…")
		if i == sel {
			rows = append(rows, ansi.Truncate(output.Accent("› "+usage)+desc, m.width, ""))
		} else {
			rows = append(rows, ansi.Truncate("  "+usage+output.Dim(desc), m.width, ""))
		}
	}
	return rows
}
