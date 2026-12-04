package chat

import (
	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"

	"github.com/exploreomni/omni-cli/internal/output"
)

// pickerItem is one row of a picker: a model or a conversation.
type pickerItem struct {
	title, desc string
	model       *Model
	convID      string
}

func (i pickerItem) Title() string       { return i.title }
func (i pickerItem) Description() string { return i.desc }
func (i pickerItem) FilterValue() string { return i.title + " " + i.desc }

// picker is a full-screen list to choose a model or a conversation from,
// filtered by typing.
type picker struct {
	list list.Model
}

func newPicker(title string, items []list.Item, selected int, dark bool, width, height int) *picker {
	delegate := list.NewDefaultDelegate()
	delegate.Styles = list.NewDefaultItemStyles(dark)
	l := list.New(items, delegate, width, height)
	l.Styles = list.DefaultStyles(dark)
	l.Title = title
	l.DisableQuitKeybindings()
	l.SetStatusBarItemName("match", "matches")
	if selected > 0 {
		l.Select(selected)
	}
	return &picker{list: l}
}

func newModelPicker(models []Model, current string, dark bool, width, height int) *picker {
	items := make([]list.Item, len(models))
	selected := 0
	for i := range models {
		items[i] = pickerItem{title: models[i].Label(), desc: output.SingleLine(models[i].ID), model: &models[i]}
		if models[i].ID == current {
			selected = i
		}
	}
	return newPicker("Pick a model", items, selected, dark, width, height)
}

func newConversationPicker(convs []ConversationSummary, dark bool, width, height int) *picker {
	items := make([]list.Item, len(convs))
	for i, c := range convs {
		// The title is the latest message, so say so, and when the
		// conversation began: its first question is not in the list.
		desc := "last message " + shortTime(c.UpdatedAt)
		if c.CreatedAt != "" {
			desc += " · started " + shortTime(c.CreatedAt)
		}
		items[i] = pickerItem{title: orDefault(c.Label(), "(untitled)"), desc: output.SingleLine(desc), convID: c.ID}
	}
	return newPicker("Resume a conversation", items, 0, dark, width, height)
}

func (p *picker) resize(width, height int) { p.list.SetSize(width, height) }

func (p *picker) view() string { return p.list.View() }

// pickerKey handles a key press while a picker is open: enter chooses, esc
// closes, and everything else moves or filters the list.
func (m *tui) pickerKey(msg tea.KeyPressMsg) tea.Cmd {
	filtering := m.picker.list.FilterState() == list.Filtering
	switch msg.String() {
	case "ctrl+c", "ctrl+d":
		m.closePicker()
		return nil
	case "esc":
		if !filtering && m.picker.list.FilterState() != list.FilterApplied {
			m.closePicker()
			return nil
		}
	case "enter":
		if !filtering {
			item, ok := m.picker.list.SelectedItem().(pickerItem)
			m.picker = nil
			switch {
			case !ok:
				m.pendingPrompt = ""
			case item.model != nil:
				return m.chooseModel(*item.model)
			default:
				m.loading = "resuming conversation"
				return m.fetchResume(item.convID)
			}
			return nil
		}
	}
	var cmd tea.Cmd
	m.picker.list, cmd = m.picker.list.Update(msg)
	return cmd
}

func (m *tui) closePicker() {
	m.picker, m.pendingPrompt = nil, ""
}
