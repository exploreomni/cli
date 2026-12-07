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

// footerHint is shown at the right of the footer when there is room.
const footerHint = "/help · ctrl+d quit"

// View draws the chat on the alternate screen, where the input stays put
// while the conversation scrolls. The mouse is reported to the chat so the
// wheel scrolls the conversation, leaving Up and Down for the input history.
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
	rows := []string{m.view.View(), m.statusLine()}
	rows = append(rows, m.menuView()...)
	rows = append(rows,
		m.modelRule(),
		m.input.View(),
		output.Dim(strings.Repeat("─", m.width)),
		m.footer(),
	)
	rows = append(rows, make([]string, m.bottomPad())...)
	return strings.Join(rows, "\n")
}

// bottomPad is how many blank rows sit under the footer, so it doesn't rest
// on the bottom edge of the window. A short window gives the row to the
// conversation.
func (m *tui) bottomPad() int {
	if m.height >= 12 {
		return 1
	}
	return 0
}

// footerIndent lines the footer up with the text of the input above it.
const footerIndent = "  "

// modelRule is the rule above the input, with the model's name set into its
// right end.
func (m *tui) modelRule() string {
	s := m.session
	label := s.ModelName
	if label == "" {
		label = orDefault(shortID(s.Model), "no model")
	}
	label = ansi.Truncate(output.SingleLine(label), max(m.width-8, 0), "…")
	// "── label ─": a space either side of the label and one dash after it.
	lead := m.width - lipgloss.Width(label) - 3
	if label == "" || lead < 2 {
		return output.Dim(strings.Repeat("─", m.width))
	}
	return output.Dim(strings.Repeat("─", lead)+" ") + output.Accent(label) + output.Dim(" ─")
}

// footer is the line under the input: the profile, topic and branch, then
// the conversation's ID as a link to it in Omni, with a hint at the right when
// there is room. A window too narrow for the whole ID shows a short one, and
// one narrower still drops fields from the right.
func (m *tui) footer() string {
	s := m.session
	fields := []string{
		output.SingleLine(s.Profile),
		"topic: " + output.SingleLine(orDefault(s.Topic, "auto")),
		"branch: " + output.SingleLine(orDefault(s.Branch, "main")),
	}
	left := footerIndent + strings.Join(fields, " · ")
	conv := output.SingleLine(orDefault(s.Conv, "new conversation"))
	if lipgloss.Width(left+" · "+conv) > m.width {
		conv = shortID(conv)
	}
	if lipgloss.Width(left+" · "+conv) > m.width {
		// No room for the conversation: keep what fits of the rest.
		line := footerIndent + fields[0]
		for _, f := range fields[1:] {
			if lipgloss.Width(line+" · "+f) > m.width {
				break
			}
			line += " · " + f
		}
		return output.Dim(ansi.Truncate(line, m.width, "…"))
	}
	line := output.Dim(left+" · ") + output.Link(output.Dim(conv), s.ConvURL)
	used := lipgloss.Width(left + " · " + conv)
	if gap := m.width - used - lipgloss.Width(footerHint); gap >= 3 {
		line += strings.Repeat(" ", gap) + output.Dim(footerHint)
	}
	return line
}

// statusLine shows what is in flight; when nothing is, how the last question
// ended, or that there is more of the conversation below.
func (m *tui) statusLine() string {
	var left, right string
	switch {
	case m.asking:
		left = m.progress
		if m.pollFailures > 0 {
			left = retrying
		}
		left = output.SingleLine(left) + " · " + elapsed(time.Since(m.started))
		if !m.cancelRequested {
			right = "esc to cancel"
		}
	case m.loading != "":
		left = m.loading
	case !m.view.AtBottom():
		return output.Dim(ansi.Truncate("↓ more below", m.width, ""))
	default:
		return output.Dim(ansi.Truncate(m.outcome, m.width, "…"))
	}
	spin := m.spin.View() + " "
	room := m.width - lipgloss.Width(spin)
	if right != "" && lipgloss.Width(left)+lipgloss.Width(right)+2 <= room {
		pad := room - lipgloss.Width(left) - lipgloss.Width(right)
		return output.Accent(spin) + output.Dim(left+strings.Repeat(" ", pad)+right)
	}
	return output.Accent(spin) + output.Dim(ansi.Truncate(left, max(room, 0), "…"))
}

// elapsed formats a duration the way a person would say it: 43s, 3m 43s,
// 1h 2m.
func elapsed(d time.Duration) string {
	secs := int(d.Seconds())
	switch {
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm %ds", secs/60, secs%60)
	}
	return fmt.Sprintf("%dh %dm", secs/3600, secs%3600/60)
}
