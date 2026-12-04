package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/lipgloss"
)

// harness drives a tui the way the Bubble Tea runtime would, minus the
// terminal: it feeds messages in and runs the commands that come back.
type harness struct {
	t *testing.T
	m *tui
}

func newHarness(t *testing.T, c *Client, s *Session) *harness {
	t.Helper()
	fastPolls(t)
	h := &harness{t: t, m: newTUI(context.Background(), s, c)}
	h.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	return h
}

// send delivers a message and then every chat message its commands produce.
// Messages of other types (spinner ticks, cursor blinks) would loop forever
// and are dropped.
func (h *harness) send(msg tea.Msg) {
	h.t.Helper()
	_, cmd := h.m.Update(msg)
	h.run(cmd)
}

func (h *harness) run(cmd tea.Cmd) {
	h.t.Helper()
	if cmd == nil {
		return
	}
	// A cursor blink or spinner tick sleeps before it answers; requests to
	// the fake API answer at once, so anything slow is not a chat message.
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var result tea.Msg
	select {
	case result = <-done:
	case <-time.After(100 * time.Millisecond):
		return
	}
	switch msg := result.(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			h.run(c)
		}
	case submittedMsg, statusMsg, pollMsg, resultMsg, cancelledMsg, modelsMsg, conversationsMsg, resumedMsg:
		h.send(msg)
	}
}

func (h *harness) typeLine(text string) {
	h.t.Helper()
	h.send(typed(text))
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
}

func (h *harness) screen() string { return h.m.View().Content }

func (h *harness) wantScreen(parts ...string) {
	h.t.Helper()
	screen := h.screen()
	for _, p := range parts {
		if !strings.Contains(screen, p) {
			h.t.Errorf("screen missing %q:\n%s", p, screen)
		}
	}
}

func TestTUIAskShowsAnswer(t *testing.T) {
	f, c := newFake(t)
	f.polls = 2
	s := NewSession("", NewStore(t.TempDir()))
	s.SetModel("model-1", "Sales")
	h := newHarness(t, c, s)
	h.wantScreen("omni chat", "Sales", "topic: auto", "conv new", "enter send")

	h.typeLine("how many orders")
	if len(f.submits) != 1 || f.submits[0].Prompt != "how many orders" {
		t.Fatalf("submits = %+v", f.submits)
	}
	if f.statusHit != 3 {
		t.Errorf("status polled %d times, want 3", f.statusHit)
	}
	if h.m.busy() || h.m.input.Value() != "" {
		t.Errorf("after the answer: busy %v, input %q", h.m.busy(), h.m.input.Value())
	}
	h.wantScreen("> how many orders", "There were 42 orders.", "Mon", "conv conv-1", "topic: Orders")
	if len(s.Transcript) != 2 || s.Conv != "conv-1" {
		t.Errorf("transcript = %+v, conv %q", s.Transcript, s.Conv)
	}
	if hist := s.Store.History(); len(hist) != 1 || hist[0] != "how many orders" {
		t.Errorf("history = %q", hist)
	}
}

func TestTUIProgressAndCancel(t *testing.T) {
	f, c := newFake(t)
	f.polls = 1 << 30
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)

	// Stop after the first status so the job is still running.
	h.send(typed("slow question"))
	_, cmd := h.m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	h.wantScreen("sending", "esc to cancel")
	_, cmd = h.m.Update(cmd())   // submitted
	_, poll := h.m.Update(cmd()) // first status: executing
	h.wantScreen("Running query", "esc to cancel")

	// Input typed while a job runs is kept, not sent.
	h.send(typed("next"))
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(f.submits) != 1 || h.m.input.Value() != "next" {
		t.Errorf("submits %d, input %q; want the second question held", len(f.submits), h.m.input.Value())
	}

	h.send(tea.KeyPressMsg{Code: tea.KeyEscape})
	if len(f.cancelled) != 1 {
		t.Fatalf("cancel requests = %d, want 1", len(f.cancelled))
	}
	h.wantScreen("cancelling")
	h.send(tea.KeyPressMsg{Code: tea.KeyEscape}) // a second esc does not cancel twice
	if len(f.cancelled) != 1 {
		t.Errorf("cancel requests = %d after a second esc", len(f.cancelled))
	}

	// The job reports cancelled on the next poll.
	f.mu.Lock()
	f.polls, f.final = 0, StateCancelled
	f.mu.Unlock()
	h.run(poll)
	if h.m.busy() {
		t.Error("still busy after the job was cancelled")
	}
	h.wantScreen("cancelled")
	if len(s.Transcript) != 0 {
		t.Errorf("the cancelled prompt stayed in the transcript: %+v", s.Transcript)
	}
}

func TestTUIFailedJobAndSubmitError(t *testing.T) {
	f, c := newFake(t)
	f.final = StateFailed
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)
	h.typeLine("q")
	h.wantScreen("failed: boom", "the warehouse said no")

	f.submitErr = 409
	h.typeLine("again")
	h.wantScreen("An active job already exists")
	if h.m.busy() {
		t.Error("still busy after a refused submit")
	}
}

func TestTUIModelPicker(t *testing.T) {
	f, c := newFake(t)
	s := NewSession("", nil)
	h := newHarness(t, c, s)

	// With no model, a question opens the picker and is asked once one is chosen.
	h.typeLine("how many orders")
	if h.m.picker == nil {
		t.Fatal("no picker opened for a question without a model")
	}
	h.wantScreen("Pick a model", "Sales", "model-1", "(unnamed)")
	if len(f.submits) != 0 {
		t.Fatal("question sent before a model was picked")
	}
	h.send(tea.KeyPressMsg{Code: tea.KeyDown})
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if h.m.picker != nil || s.Model != "model-2" {
		t.Fatalf("after picking: picker open %v, model %q", h.m.picker != nil, s.Model)
	}
	if len(f.submits) != 1 || f.submits[0].ModelID != "model-2" || f.submits[0].Prompt != "how many orders" {
		t.Errorf("submits = %+v, want the held question on model-2", f.submits)
	}

	// Typing filters; esc closes without choosing.
	h.typeLine("/model")
	h.send(typed("/"))
	h.send(typed("sal"))
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter}) // apply the filter
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter}) // choose the one match
	if s.Model != "model-1" || s.ModelName != "Sales" {
		t.Errorf("filtered pick chose %q (%q), want model-1", s.Model, s.ModelName)
	}
	h.typeLine("/model")
	h.send(tea.KeyPressMsg{Code: tea.KeyEscape})
	if h.m.picker != nil || s.Model != "model-1" {
		t.Errorf("esc: picker open %v, model %q", h.m.picker != nil, s.Model)
	}

	h.typeLine("/model nope")
	h.wantScreen("no model matches 'nope'")
	h.typeLine("/model 2")
	if s.Model != "model-2" {
		t.Errorf("/model 2 chose %q", s.Model)
	}
}

func TestTUIResume(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	h := newHarness(t, c, s)
	h.typeLine("/resume")
	h.wantScreen("Resume a conversation", "how many orders", "2026-12-01 10:20")
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if h.m.picker != nil || s.Conv != "conv-1" || s.Model != "model-9" {
		t.Fatalf("after resume: picker %v conv %q model %q", h.m.picker != nil, s.Conv, s.Model)
	}
	h.wantScreen("> how many orders", "There were 42 orders.", "resumed conv-1", "conv conv-1")

	h.typeLine("/new")
	if s.Conv != "" || strings.Contains(h.screen(), "There were 42 orders.") {
		t.Errorf("/new kept conversation %q or its transcript on screen", s.Conv)
	}
	h.wantScreen("new conversation", "conv new")

	// Resuming at start, as --resume=<id> does.
	s2 := NewSession("", nil)
	m := newTUI(context.Background(), s2, c)
	m.resumeID = "conv-1"
	h2 := &harness{t: t, m: m}
	h2.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	h2.run(m.Init())
	if s2.Conv != "conv-1" {
		t.Errorf("--resume=<id> left conversation %q", s2.Conv)
	}
}

func TestTUIInputEditing(t *testing.T) {
	_, c := newFake(t)
	store := NewStore(t.TempDir())
	_ = store.AppendHistory("older")
	_ = store.AppendHistory("newer")
	s := NewSession("", store)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)
	key := func(k rune) { h.send(tea.KeyPressMsg{Code: k}) }

	// Up and down walk the history and come back to what was being typed.
	h.send(typed("draft"))
	key(tea.KeyUp)
	if got := h.m.input.Value(); got != "newer" {
		t.Errorf("up = %q, want newer", got)
	}
	key(tea.KeyUp)
	key(tea.KeyUp)
	if got := h.m.input.Value(); got != "older" {
		t.Errorf("up past the oldest = %q, want older", got)
	}
	key(tea.KeyDown)
	key(tea.KeyDown)
	if got := h.m.input.Value(); got != "draft" {
		t.Errorf("down to the end = %q, want draft", got)
	}

	// A trailing backslash and alt+enter both continue on a new line.
	h.m.setInput(`one\`)
	key(tea.KeyEnter)
	h.send(typed("two"))
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	h.send(typed("three"))
	if got := h.m.input.Value(); got != "one\ntwo\nthree" {
		t.Errorf("multi-line input = %q", got)
	}
	if h.m.input.Height() != 3 {
		t.Errorf("input height = %d, want 3", h.m.input.Height())
	}
	if total := strings.Count(h.screen(), "\n") + 1; total != 24 {
		t.Errorf("screen is %d rows with a 3-line input, want 24", total)
	}

	// Ctrl+C clears the input first, and quits only when it is empty.
	_, cmd := h.m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd != nil || h.m.input.Value() != "" {
		t.Errorf("ctrl+c with input: cmd %v, input %q", cmd != nil, h.m.input.Value())
	}
	_, cmd = h.m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("ctrl+c on an empty input did not quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("ctrl+c on an empty input did not quit")
	}
	h.m.setInput("/exit")
	_, cmd = h.m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("/exit did not quit")
	}
}

func TestTUILayoutFitsWindow(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.Scope = Scope{Model: "model-1", ModelName: "A model with a rather long name", Topic: "Orders and fulfilment", Branch: "feature-branch"}
	h := newHarness(t, c, s)
	for i := 0; i < 40; i++ {
		h.m.add(Block{Kind: BlockNote, Text: "line " + strings.Repeat("x", 100)})
	}
	for _, size := range [][2]int{{120, 40}, {80, 24}, {50, 12}, {30, 8}} {
		h.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(h.screen(), "\n")
		wantRows := size[1]
		if size[0] < 40 {
			wantRows-- // no hint line on a narrow window
		}
		if len(lines) != wantRows {
			t.Errorf("%dx%d: screen is %d rows, want %d", size[0], size[1], len(lines), wantRows)
		}
		for i, l := range lines {
			if w := lipglossWidth(l); w > size[0] {
				t.Errorf("%dx%d: row %d is %d columns wide: %q", size[0], size[1], i, w, l)
			}
		}
	}
	if !strings.Contains(h.screen(), "omni chat") {
		t.Errorf("header lost on a narrow window:\n%s", h.screen())
	}
}

func lipglossWidth(s string) int { return lipgloss.Width(s) }

// typed is the key press a terminal reports for typed characters.
func typed(s string) tea.KeyPressMsg {
	r := []rune(s)
	return tea.KeyPressMsg{Code: r[0], Text: s}
}

func TestTUIWideResultTableFitsWithLinks(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	h := newHarness(t, c, s)
	csv := "Ticket,Account,Title,Status,Assignee,Created,Link\n" +
		"88222,Partner Infinite lambda,Latest QS invoicing status inquiry,Waiting on Customer,Jon Bale,2026-12-04 01:19:17.967,https://app.usepylon.com/issues?issueNumber=88222\n" +
		"88224,Totemic,Client-facing implementation perspective,New,Eoghan McNamara,2026-12-04 01:58:07.988,https://app.usepylon.com/issues?issueNumber=88224\n"
	h.m.add(Block{Kind: BlockAnswer, Text: "Two tickets.", CSV: csv})
	screen := h.screen()
	for i, l := range strings.Split(screen, "\n") {
		if w := lipgloss.Width(l); w > 80 {
			t.Errorf("row %d is %d columns wide: %q", i, w, l)
		}
	}
	// One line per ticket, each link whole behind its shortened text.
	for _, want := range []string{"Jon Bale", "│ 88224  │", "\x1b]8;;https://app.usepylon.com/issues?issueNumber=88222", "…r=88224"} {
		if !strings.Contains(screen, want) {
			t.Errorf("screen missing %q:\n%s", want, screen)
		}
	}
	if n := strings.Count(screen, "│ 8822"); n != 2 {
		t.Errorf("tickets take %d table lines, want 2", n)
	}
}
