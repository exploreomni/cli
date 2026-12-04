package chat

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/exploreomni/omni-cli/internal/output"
)

const hints = "enter send · alt+enter newline · pgup/pgdn scroll · /help · ctrl+d quit"

// View draws the chat on the alternate screen, with the mouse wheel
// scrolling the transcript.
func (m *tui) View() tea.View {
	v := tea.NewView(m.screen())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func (m *tui) screen() string {
	if m.width == 0 {
		return ""
	}
	if m.picker != nil {
		return m.picker.view()
	}
	rows := []string{
		m.header(),
		m.view.View(),
		m.statusLine(),
		output.Dim(strings.Repeat("─", m.width)),
		m.input.View(),
	}
	if m.width >= 40 {
		rows = append(rows, output.Dim(ansi.Truncate(hints, m.width, "…")))
	}
	return strings.Join(rows, "\n")
}

// header names what the chat is asking against, dropping fields from the
// right until it fits the window.
func (m *tui) header() string {
	s := m.session
	model := s.ModelName
	if model == "" {
		model = orDefault(shortID(s.Model), "no model")
	}
	fields := []string{
		output.SingleLine(model),
		"topic: " + output.SingleLine(orDefault(s.Topic, "auto")),
		"branch: " + output.SingleLine(orDefault(s.Branch, "main")),
		"conv " + orDefault(shortID(s.Conv), "new"),
	}
	title := "omni chat"
	line := title
	for _, f := range fields {
		next := line + " · " + f
		if lipgloss.Width(next) > m.width {
			break
		}
		line = next
	}
	if lipgloss.Width(line) > m.width {
		return ansi.Truncate(line, m.width, "")
	}
	return output.Accent(styleBold.Render(title)) + output.Dim(strings.TrimPrefix(line, title))
}

// statusLine shows what is in flight, or nothing when the chat is idle.
func (m *tui) statusLine() string {
	var left, right string
	switch {
	case m.asking:
		elapsed := int(time.Since(m.started).Seconds())
		left = fmt.Sprintf("%s (%ds)", output.SingleLine(m.progress), elapsed)
		if !m.cancelRequested {
			right = "esc to cancel"
		}
	case m.loading != "":
		left = m.loading
	default:
		if !m.view.AtBottom() {
			return output.Dim(ansi.Truncate("↓ more below (pgdn)", m.width, ""))
		}
		return ""
	}
	spin := m.spin.View() + " "
	room := m.width - lipgloss.Width(spin)
	if right != "" && lipgloss.Width(left)+lipgloss.Width(right)+2 <= room {
		pad := room - lipgloss.Width(left) - lipgloss.Width(right)
		return output.Accent(spin) + output.Dim(left+strings.Repeat(" ", pad)+right)
	}
	return output.Accent(spin) + output.Dim(ansi.Truncate(left, max(room, 0), "…"))
}
