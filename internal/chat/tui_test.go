package chat

import (
	"charm.land/bubbles/v2/list"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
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
	case submittedMsg, statusMsg, pollMsg, resultMsg, cancelledMsg, modelsMsg, modelNameMsg, topicMsg, branchMsg, conversationsMsg, resumedMsg, list.FilterMatchesMsg:
		h.send(msg)
	}
}

// request runs the command returned for an input that started a request and
// returns the request's message, leaving out the spinner tick started with it.
func request(cmd tea.Cmd) tea.Msg {
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		return batch[0]()
	}
	return msg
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
	h.wantScreen("Sales ─", "default · topic: auto · branch: main · new conversation", "/help · ctrl+d quit", "❯ ")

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
	h.wantScreen("how many orders", "There were 42 orders.", "Mon", "topic: Orders", "answered in 0s")
	// The footer carries the conversation's ID as a link to it in Omni.
	lines := strings.Split(h.screen(), "\n")
	if footer := lines[len(lines)-2]; !strings.Contains(footer, "\x1b]8;;https://example.omniapp.co/chat/conv-1") || !strings.Contains(ansi.Strip(footer), "branch: main · conv-1") {
		t.Errorf("footer = %q, want the conversation ID linked to Omni", footer)
	}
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
	_, cmd = h.m.Update(request(cmd)) // submitted
	_, poll := h.m.Update(cmd())      // first status: executing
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
	h.wantScreen("cancelled", "cancelled after 0s")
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
	h.wantScreen("failed: boom", "the warehouse said no", "failed after 0s")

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
	// The filter narrows the list to its matches, wherever they sit in it.
	h.typeLine("/model")
	h.send(typed("/"))
	h.send(typed("unnamed"))
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if s.Model != "model-2" {
		t.Errorf("filtering for the second model chose %q, want model-2", s.Model)
	}
	h.typeLine("/model sales")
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
	f, c := newFake(t)
	s := NewSession("", nil)
	h := newHarness(t, c, s)
	h.typeLine("/resume")
	h.wantScreen("Resume a conversation", "how many orders", "last message 2026-12-01 02:20 · started 2026-12-01 01:05")
	if len(f.pageSizes) != 1 || f.pageSizes[0] != "100" {
		t.Errorf("conversations requested with pageSize %q, want one request for 100", f.pageSizes)
	}
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if h.m.picker != nil || s.Conv != "conv-1" || s.Model != "model-9" {
		t.Fatalf("after resume: picker %v conv %q model %q", h.m.picker != nil, s.Conv, s.Model)
	}
	h.wantScreen("how many orders", "There were 42 orders.", "resumed conv-1", "\x1b]8;;https://example.omniapp.co/chat/conv-1")

	h.typeLine("/new")
	if s.Conv != "" || strings.Contains(h.screen(), "There were 42 orders.") {
		t.Errorf("/new kept conversation %q or its transcript on screen", s.Conv)
	}
	lines := strings.Split(h.screen(), "\n")
	if footer := lines[len(lines)-2]; strings.Contains(footer, "\x1b]8") || !strings.Contains(footer, "· new conversation") {
		t.Errorf("footer after /new = %q, want no conversation and no link", footer)
	}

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
	s := NewSession("Acme Internal", nil)
	s.Scope = Scope{Model: "model-1", ModelName: "Omni Snowflake", Topic: "Orders and fulfilment", Branch: "feature-branch"}
	h := newHarness(t, c, s)
	for i := 0; i < 40; i++ {
		h.m.add(Block{Kind: BlockNote, Text: "line " + strings.Repeat("x", 100)})
	}
	for _, size := range [][2]int{{120, 40}, {80, 24}, {50, 12}, {30, 8}, {12, 6}} {
		h.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(h.screen(), "\n")
		if len(lines) != size[1] {
			t.Errorf("%dx%d: screen is %d rows", size[0], size[1], len(lines))
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > size[0] {
				t.Errorf("%dx%d: row %d is %d columns wide: %q", size[0], size[1], i, w, l)
			}
		}
	}

	// The input sits between two rules, the upper one naming the model, with
	// one footer line beneath.
	h.send(tea.WindowSizeMsg{Width: 90, Height: 24})
	lines := strings.Split(ansi.Strip(h.screen()), "\n")
	band := lines[len(lines)-5:]
	if !strings.HasPrefix(band[0], "──") || !strings.HasSuffix(band[0], " Omni Snowflake ─") || lipgloss.Width(band[0]) != 90 {
		t.Errorf("rule above the input = %q", band[0])
	}
	if !strings.HasPrefix(band[1], "❯ ") {
		t.Errorf("input row = %q", band[1])
	}
	if band[2] != strings.Repeat("─", 90) {
		t.Errorf("rule below the input = %q", band[2])
	}
	if !strings.HasPrefix(band[3], "  Acme Internal") || band[4] != "" {
		t.Errorf("footer = %q, row under it = %q; want the footer with a blank row beneath", band[3], band[4])
	}
	// A short window has no row to spare for the padding.
	h.send(tea.WindowSizeMsg{Width: 90, Height: 10})
	if short := strings.Split(ansi.Strip(h.screen()), "\n"); !strings.HasPrefix(short[len(short)-1], "  Acme Internal") {
		t.Errorf("last row of a 10-row window = %q, want the footer", short[len(short)-1])
	}

	footer := func(width int) string {
		h.send(tea.WindowSizeMsg{Width: width, Height: 24})
		lines := strings.Split(ansi.Strip(h.screen()), "\n")
		return lines[len(lines)-2]
	}
	const scope = "  Acme Internal · topic: Orders and fulfilment · branch: feature-branch · "
	s.Conv, s.ConvURL = "2ade1645-2428-4786-917d-475a9aa4133f", "https://omni.example/chat/2ade1645-2428-4786-917d-475a9aa4133f"
	// Wide: the whole ID, and the hint at the right edge.
	if got := footer(140); !strings.HasPrefix(got, scope+s.Conv+" ") || !strings.HasSuffix(got, "/help · ctrl+d quit") || lipgloss.Width(got) != 140 {
		t.Errorf("footer at 140 = %q", got)
	}
	// No room for the hint, then none for the whole ID, then none for the ID.
	if got := footer(112); got != scope+s.Conv {
		t.Errorf("footer at 112 = %q", got)
	}
	if got := footer(90); got != scope+"2ade1645" {
		t.Errorf("footer at 90 = %q", got)
	}
	if got := footer(50); got != "  Acme Internal · topic: Orders and fulfilment" {
		t.Errorf("footer at 50 = %q", got)
	}
	// The link wraps the ID however much of it is shown.
	h.send(tea.WindowSizeMsg{Width: 90, Height: 24})
	if !strings.Contains(h.screen(), "\x1b]8;;"+s.ConvURL) {
		t.Errorf("shortened conversation ID is not a link:\n%q", h.screen())
	}
}

func TestElapsed(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Second:    "5s",
		59 * time.Second:   "59s",
		60 * time.Second:   "1m 0s",
		223 * time.Second:  "3m 43s",
		3725 * time.Second: "1h 2m",
	} {
		if got := elapsed(d); got != want {
			t.Errorf("elapsed(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestTUIResolvesModelName(t *testing.T) {
	_, c := newFake(t)
	store := NewStore(t.TempDir())
	s := NewSession("", store)
	s.SetModel("model-1", "") // as -m does: an ID, no name
	h := newHarness(t, c, s)
	h.wantScreen(" model-1 ─")
	h.run(h.m.Init())
	h.wantScreen(" Sales ─")
	if got := store.Load("default").ModelName; got != "Sales" {
		t.Errorf("remembered model name = %q, want Sales", got)
	}

	// An ID the list doesn't have keeps showing, shortened.
	s2 := NewSession("", nil)
	s2.SetModel("0123456789abcdef", "")
	h2 := newHarness(t, c, s2)
	h2.run(h2.m.Init())
	h2.wantScreen(" 01234567 ─")
}

func TestTUIGivesUpOnAStalledJob(t *testing.T) {
	f, c := newFake(t)
	f.polls = 1 << 30
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)
	h.send(typed("slow question"))
	_, cmd := h.m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, cmd = h.m.Update(request(cmd)) // submitted
	_, _ = h.m.Update(cmd())          // first status: executing
	if !h.m.busy() {
		t.Fatal("not waiting on the job")
	}
	// The same status again, after the job has been silent too long.
	h.m.stall.since = time.Now().Add(-stallTimeout)
	h.send(pollMsg{jobID: h.m.jobID})
	if h.m.busy() || len(f.cancelled) != 1 {
		t.Errorf("busy %v, cancel requests %d; want the wait over and the job cancelled", h.m.busy(), len(f.cancelled))
	}
	h.wantScreen("the job reported nothing new for 10m 0s", "stopped after")
}

func TestTUISpinnerTicksOnlyWhileBusy(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	h := newHarness(t, c, s)
	if _, cmd := h.m.Update(h.m.spin.Tick()); cmd != nil {
		t.Error("an idle chat re-armed the spinner tick")
	}
	h.m.loading = "loading models"
	if _, cmd := h.m.Update(h.m.spin.Tick()); cmd == nil {
		t.Error("a busy chat stopped the spinner tick")
	}
	h.m.loading = ""
	// Becoming busy starts the tick again.
	h.send(typed("/model"))
	if _, cmd := h.m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil || !h.m.busy() {
		t.Errorf("starting a request: busy %v, command nil %v", h.m.busy(), cmd == nil)
	}
}

func TestTUIRidesOutFailedPolls(t *testing.T) {
	f, c := newFake(t)
	f.polls, f.statusErrs, f.statusErrCode = 1, 3, 503
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)

	// Stop at the first failed poll to see what the status line says.
	h.send(typed("q"))
	_, cmd := h.m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, cmd = h.m.Update(request(cmd)) // submitted
	_, retry := h.m.Update(cmd())
	h.wantScreen(retrying, "esc to cancel")
	h.run(retry)
	h.wantScreen("There were 42 orders.", "answered in")
	if strings.Contains(h.screen(), "status unavailable") {
		t.Errorf("a poll failure that recovered was reported:\n%s", h.screen())
	}

	// A server that stays down, and a job the API refuses outright.
	for code, wantPolls := range map[int]int{502: maxPollFailures + 1, 404: 1} {
		f.mu.Lock()
		f.statusErrs, f.statusErrCode = 100, code
		f.mu.Unlock()
		h.typeLine("again")
		h.wantScreen("status unavailable", "failed after")
		if h.m.busy() {
			t.Errorf("HTTP %d: still waiting after giving up", code)
		}
		if polls := 100 - f.statusErrs; polls != wantPolls {
			t.Errorf("HTTP %d: status requested %d times, want %d", code, polls, wantPolls)
		}
	}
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

// typed is the key press a terminal reports for typed characters.
func typed(s string) tea.KeyPressMsg {
	r := []rune(s)
	return tea.KeyPressMsg{Code: r[0], Text: s}
}

func TestTUIWheelScrollsConversationArrowsRecallHistory(t *testing.T) {
	_, c := newFake(t)
	store := NewStore(t.TempDir())
	_ = store.AppendHistory("an earlier question")
	s := NewSession("", store)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)
	for i := 0; i < 60; i++ {
		h.m.add(Block{Kind: BlockNote, Text: fmt.Sprintf("line %d", i)})
	}
	if v := h.m.View(); !v.AltScreen || v.MouseMode == tea.MouseModeNone {
		t.Fatalf("alt screen %v, mouse mode %v; want the input pinned and the wheel reported", v.AltScreen, v.MouseMode)
	}
	h.wantScreen("line 59", "❯ ")
	bottom := h.m.view.YOffset()

	// The wheel moves the conversation and leaves the input alone.
	for i := 0; i < 3; i++ {
		h.send(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	}
	if h.m.view.YOffset() >= bottom {
		t.Errorf("wheel up left the conversation at offset %d (was %d)", h.m.view.YOffset(), bottom)
	}
	if h.m.input.Value() != "" {
		t.Errorf("wheel changed the input to %q", h.m.input.Value())
	}
	h.wantScreen("↓ more below", "❯ ", "ctrl+d quit")
	if strings.Contains(h.screen(), "line 59") {
		t.Errorf("the last line is still showing after scrolling up")
	}

	// Up recalls the previous input and does not scroll.
	scrolled := h.m.view.YOffset()
	h.send(tea.KeyPressMsg{Code: tea.KeyUp})
	if h.m.input.Value() != "an earlier question" || h.m.view.YOffset() != scrolled {
		t.Errorf("up: input %q, offset %d (was %d)", h.m.input.Value(), h.m.view.YOffset(), scrolled)
	}

	for i := 0; i < 30; i++ {
		h.send(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	}
	if h.m.view.YOffset() != bottom {
		t.Errorf("wheel down stopped at offset %d, want the bottom %d", h.m.view.YOffset(), bottom)
	}
	// A click or drag is ignored.
	h.send(tea.MouseClickMsg{Button: tea.MouseLeft, X: 3, Y: 3})
	if h.m.view.YOffset() != bottom || h.m.input.Value() != "an earlier question" {
		t.Error("a click moved the conversation or changed the input")
	}
}

func TestTUIInputGrowsWithWrappedText(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	h := newHarness(t, c, s)
	h.send(tea.WindowSizeMsg{Width: 40, Height: 24})
	rows := func() int { return strings.Count(h.screen(), "\n") + 1 }

	// One long line, typed a word at a time, wraps onto more rows of the box.
	words := strings.Repeat("wrapping ", 4)
	for i := 0; i < 3; i++ {
		h.send(typed(words))
	}
	if got := h.m.input.Height(); got < 3 || got > maxInputLines {
		t.Fatalf("input is %d rows for 108 characters at width 40, want it grown to fit", got)
	}
	if h.m.input.LineCount() != 1 {
		t.Fatalf("the text was split into %d lines, want one wrapped line", h.m.input.LineCount())
	}
	if rows() != 24 {
		t.Errorf("screen is %d rows with a wrapped input, want 24", rows())
	}
	if !strings.Contains(ansi.Strip(h.screen()), "wrapping wrapping") {
		t.Errorf("typed text not on screen:\n%s", ansi.Strip(h.screen()))
	}

	// It stops growing at the cap and keeps taking text.
	for i := 0; i < 10; i++ {
		h.send(typed(words))
	}
	if got := h.m.input.Height(); got != maxInputLines {
		t.Errorf("input is %d rows, want the cap of %d", got, maxInputLines)
	}
	if got := len(h.m.input.Value()); got != 52*len("wrapping ") {
		t.Errorf("input holds %d characters, want %d: typing stopped at the cap", got, 52*len("wrapping "))
	}
	if rows() != 24 {
		t.Errorf("screen is %d rows at the cap, want 24", rows())
	}

	// Sending it gives the rows back.
	h.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := h.m.input.Height(); got != 1 {
		t.Errorf("input is %d rows after sending, want 1", got)
	}
	if rows() != 24 {
		t.Errorf("screen is %d rows after sending, want 24", rows())
	}
}

func TestTUITopicIsChecked(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	h := newHarness(t, c, s)

	h.typeLine("/topic Nope")
	if s.Topic != "" || h.m.busy() {
		t.Fatalf("unknown topic: topic %q, busy %v", s.Topic, h.m.busy())
	}
	h.wantScreen(`no topic "Nope" in this model; its topics: Orders, all_sales`)

	h.typeLine("/topic orders")
	if s.Topic != "Orders" {
		t.Fatalf("topic = %q, want Orders", s.Topic)
	}
	h.wantScreen("topic: Orders")
}

func TestTUIBranchIsChecked(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	h := newHarness(t, c, s)

	h.typeLine("/branch nope")
	if s.Branch != "" || h.m.busy() {
		t.Fatalf("unknown branch: branch %q, busy %v", s.Branch, h.m.busy())
	}
	h.wantScreen(`no branch "nope" on this model; its branches: fix-joins, Q4`)

	h.typeLine("/branch fix-joins")
	if s.Branch != "b-1" {
		t.Fatalf("branch = %q, want b-1", s.Branch)
	}
	h.wantScreen("branch: fix-joins (b-1)")
}

func TestTUICommandMenu(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	h := newHarness(t, c, s)
	key := func(code rune) { h.send(tea.KeyPressMsg{Code: code}) }

	// "/" lists the commands, and the transcript gives up the rows.
	full := h.m.view.Height()
	h.send(typed("/"))
	h.wantScreen("› /help", "/resume [n|id]", "pick a recent conversation")
	if h.m.menuRows != menuMaxRows || h.m.view.Height() != full-menuMaxRows {
		t.Errorf("menu rows %d, transcript %d of %d", h.m.menuRows, h.m.view.Height(), full)
	}

	// Typing narrows it; Tab writes the highlighted command into the input.
	h.send(typed("to"))
	h.wantScreen("› /topic [name]")
	if strings.Contains(h.screen(), "/resume") {
		t.Errorf("menu not narrowed:\n%s", h.screen())
	}
	key(tea.KeyTab)
	if got := h.m.input.Value(); got != "/topic " || h.m.menuRows != 0 || h.m.view.Height() != full {
		t.Errorf("after tab: input %q, menu rows %d", got, h.m.menuRows)
	}

	// Down moves the highlight and Enter runs that command.
	h.m.setInput("")
	h.send(typed("/s"))
	h.wantScreen("› /status")
	key(tea.KeyDown)
	key(tea.KeyUp)
	key(tea.KeyEnter)
	h.wantScreen("model:        Sales")
	if h.m.input.Value() != "" || h.m.menuRows != 0 {
		t.Errorf("after enter: input %q, menu rows %d", h.m.input.Value(), h.m.menuRows)
	}

	// Esc closes the menu and leaves the input; typing on opens it again.
	h.send(typed("/e"))
	key(tea.KeyEscape)
	if h.m.input.Value() != "/e" || h.m.menuRows != 0 {
		t.Errorf("after esc: input %q, menu rows %d", h.m.input.Value(), h.m.menuRows)
	}
	h.send(typed("x"))
	if h.m.menuRows != 2 {
		t.Errorf("menu rows after typing on = %d, want 2 (/export, /exit)", h.m.menuRows)
	}

	// A name no command starts with has no menu and is sent to Omni.
	h.m.setInput("")
	h.send(typed("/tse-review"))
	if h.m.menuRows != 0 {
		t.Errorf("menu open for a skill name")
	}

	// A recalled command does not open the menu, so Up keeps walking back.
	h.m.setInput("")
	key(tea.KeyUp)
	if h.m.input.Value() != "/status" || h.m.menuRows != 0 {
		t.Errorf("recall: input %q, menu rows %d", h.m.input.Value(), h.m.menuRows)
	}

	// A window too short for it shows no menu.
	h.m.setInput("")
	h.send(tea.WindowSizeMsg{Width: 80, Height: 8})
	h.send(typed("/"))
	if h.m.menuRows != 0 {
		t.Errorf("menu rows in a short window = %d", h.m.menuRows)
	}
}

func TestHelpListsEveryCommand(t *testing.T) {
	s := NewSession("", nil)
	for _, c := range Commands {
		if !strings.Contains(Help, c.Usage) {
			t.Errorf("help is missing %s", c.Usage)
		}
		if _, ok := s.Command(c.Name); !ok {
			t.Errorf("%s is listed but is not a command", c.Name)
		}
	}
}
