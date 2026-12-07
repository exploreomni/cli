package chat

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	lipgloss "charm.land/lipgloss/v2"

	"github.com/exploreomni/omni-cli/internal/output"
)

const (
	// maxInputLines is how tall the input box grows before it scrolls.
	maxInputLines = 6
	// maxInputContentLines is how many lines of text the input holds.
	maxInputContentLines = 10000
)

// Messages carrying the outcome of a request back to the update loop.
type (
	submittedMsg struct {
		resp *SubmitResponse
		err  error
	}
	statusMsg struct {
		jobID string
		st    *JobStatus
		err   error
	}
	pollMsg   struct{ jobID string }
	resultMsg struct {
		jobID string
		res   *JobResult
		err   error
	}
	cancelledMsg struct{ err error }
	// modelNameMsg carries the name of the model with this ID, "" if unknown.
	modelNameMsg struct{ id, name string }
	branchMsg    struct {
		model  string
		branch Branch
		err    error
	}
	topicMsg struct {
		model, name string
		err         error
	}
	modelsMsg struct {
		models []Model
		arg    string
		err    error
	}
	conversationsMsg struct {
		convs []ConversationSummary
		arg   string
		err   error
	}
	resumedMsg struct {
		r   *Resumed
		err error
	}
)

// tui is the full-screen chat: a scrolling transcript over a status line and
// an input box.
type tui struct {
	ctx     context.Context
	session *Session
	client  *Client

	width, height int
	view          viewport.Model
	input         textarea.Model
	// inputRows is the input box's height the layout was last made for.
	inputRows int
	spin      spinner.Model
	picker    *picker

	blocks []Block

	// A question in flight: asking is set from submit until its job ends,
	// prompt is what was asked, and jobID is set once the submit has answered.
	asking          bool
	prompt          string
	jobID           string
	progress        string
	started         time.Time
	cancelRequested bool
	// pollFailures counts the status requests that have failed in a row.
	pollFailures int
	// stall watches the running job for signs of life.
	stall stallWatch
	// outcome says how the last question ended and how long it took.
	outcome string
	// loading names a request other than a question that is in flight.
	loading string
	// pendingPrompt is a question waiting for a model to be picked.
	pendingPrompt string

	// dark is whether the terminal's background is dark, which picks the
	// input's and the pickers' colors.
	dark bool

	history []string
	histPos int
	draft   string

	// The command menu: menuRows is the height the layout was last made for,
	// menuSel the highlighted command, menuFor the input it was last matched
	// against, and menuClosed the input it was dismissed on.
	menuRows   int
	menuSel    int
	menuFor    string
	menuClosed string

	// resumeID and resumePick ask for a conversation to be resumed at start.
	resumeID   string
	resumePick bool
}

// RunTUI runs the full-screen chat on the terminal until the user leaves.
// resumeID resumes that conversation at start; resumePick offers the recent
// ones to choose from instead.
func RunTUI(ctx context.Context, s *Session, c *Client, resumeID string, resumePick bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := newTUI(ctx, s, c)
	m.resumeID, m.resumePick = resumeID, resumePick
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if m.jobID != "" {
		// Leaving mid-question: stop the job rather than leave it running unseen.
		stop, done := context.WithTimeout(context.Background(), cancelTimeout)
		defer done()
		_ = c.Cancel(stop, m.jobID)
	}
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}

func newTUI(ctx context.Context, s *Session, c *Client) *tui {
	in := textarea.New()
	in.Placeholder = "Ask Omni…"
	in.ShowLineNumbers = false
	in.CharLimit = 0
	in.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return promptGlyph + " "
		}
		return "  "
	})
	in.SetVirtualCursor(true)
	in.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	// The box grows with what is typed, counting lines the text wraps onto as
	// well as the ones entered, then scrolls.
	in.DynamicHeight = true
	in.MinHeight = 1
	in.MaxHeight = maxInputLines
	in.MaxContentHeight = maxInputContentLines
	in.SetHeight(1)
	in.Focus()

	sp := spinner.New()
	sp.Spinner = spinner.MiniDot

	m := &tui{ctx: ctx, session: s, client: c, input: in, spin: sp, view: viewport.New(), dark: true}
	m.styleInput()
	if s.Store != nil {
		m.history = s.Store.History()
	}
	m.histPos = len(m.history)
	m.blocks = []Block{{Kind: BlockNote, Text: "Ask a question, or type /help for commands."}}
	return m
}

// styleInput gives the input box the colors for the terminal's background,
// without the default highlight on the cursor's line.
func (m *tui) styleInput() {
	styles := textarea.DefaultStyles(m.dark)
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Focused.Base = lipgloss.NewStyle()
	styles.Focused.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color(output.BrandColor))
	m.input.SetStyles(styles)
}

func (m *tui) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, tea.RequestBackgroundColor, m.fetchModelName()}
	switch {
	case m.resumeID != "":
		m.loading = "resuming conversation"
		cmds = append(cmds, m.fetchResume(m.resumeID))
	case m.resumePick:
		m.loading = "loading conversations"
		cmds = append(cmds, m.fetchConversations(""))
	}
	if m.busy() {
		cmds = append(cmds, m.spin.Tick)
	}
	return tea.Batch(cmds...)
}

func (m *tui) busy() bool { return m.asking || m.loading != "" }

// Request commands. Each runs off the update loop and reports back with a
// message.

func (m *tui) submit(req SubmitRequest) tea.Cmd {
	return func() tea.Msg {
		resp, err := m.client.Submit(m.ctx, req)
		return submittedMsg{resp: resp, err: err}
	}
}

func (m *tui) fetchStatus(jobID string) tea.Cmd {
	return func() tea.Msg {
		st, err := m.client.Status(m.ctx, jobID)
		return statusMsg{jobID: jobID, st: st, err: err}
	}
}

func (m *tui) fetchResult(jobID string) tea.Cmd {
	return func() tea.Msg {
		res, err := m.client.Result(m.ctx, jobID)
		return resultMsg{jobID: jobID, res: res, err: err}
	}
}

func (m *tui) cancelJob(jobID string) tea.Cmd {
	return func() tea.Msg {
		return cancelledMsg{err: m.client.Cancel(m.ctx, jobID)}
	}
}

func (m *tui) fetchModels(arg string) tea.Cmd {
	return func() tea.Msg {
		models, err := m.client.Models(m.ctx)
		return modelsMsg{models: models, arg: arg, err: err}
	}
}

// fetchModelName looks up the name of the session's model when only its ID is
// known, as after -m or a resume. It does nothing when the name is known.
func (m *tui) fetchModelName() tea.Cmd {
	id := m.session.Model
	if id == "" || m.session.ModelName != "" {
		return nil
	}
	return func() tea.Msg {
		// On an error the ID is shown in the name's place.
		model, _, _ := m.client.FindModel(m.ctx, id)
		return modelNameMsg{id: id, name: model.Name}
	}
}

// fetchBranch checks arg against the branches of the session's model.
func (m *tui) fetchBranch(arg string) tea.Cmd {
	model := m.session.Model
	return func() tea.Msg {
		b, err := ResolveBranch(m.ctx, m.client, model, arg)
		return branchMsg{model: model, branch: b, err: err}
	}
}

// fetchTopic checks arg against the topics of the session's model.
func (m *tui) fetchTopic(arg string) tea.Cmd {
	model, branch := m.session.Model, m.session.Branch
	return func() tea.Msg {
		name, err := ResolveTopic(m.ctx, m.client, model, branch, arg)
		return topicMsg{model: model, name: name, err: err}
	}
}

func (m *tui) fetchConversations(arg string) tea.Cmd {
	return func() tea.Msg {
		convs, err := m.client.Conversations(m.ctx, pickerPageSize)
		return conversationsMsg{convs: convs, arg: arg, err: err}
	}
}

func (m *tui) fetchResume(id string) tea.Cmd {
	return func() tea.Msg {
		r, err := FetchResume(m.ctx, m.client, id)
		return resumedMsg{r: r, err: err}
	}
}

// Update handles a message. The spinner ticks only while something is in
// flight: it is started here when the chat becomes busy and stops re-arming
// once it is idle, so an idle chat does not redraw.
func (m *tui) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasBusy := m.busy()
	_, cmd := m.update(msg)
	if !wasBusy && m.busy() {
		cmd = tea.Batch(cmd, m.spin.Tick)
	}
	return m, cmd
}

func (m *tui) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		return m, nil
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		m.styleInput()
		return m, nil
	case tea.MouseWheelMsg:
		if m.picker != nil {
			return m, nil
		}
		var cmd tea.Cmd
		m.view, cmd = m.view.Update(msg)
		return m, cmd
	case tea.MouseMsg:
		return m, nil // clicks and drags do nothing
	case tea.KeyPressMsg:
		if m.picker != nil {
			return m, m.pickerKey(msg)
		}
		return m, m.key(msg)
	case spinner.TickMsg:
		if !m.busy() {
			return m, nil
		}
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case submittedMsg:
		if msg.err != nil {
			m.endAsk("")
			m.fail(msg.err)
			return m, nil
		}
		m.session.Submitted(m.prompt, msg.resp)
		m.jobID = msg.resp.JobID
		cmds := []tea.Cmd{m.fetchStatus(m.jobID)}
		if m.cancelRequested {
			cmds = append(cmds, m.cancelJob(m.jobID))
		}
		return m, tea.Batch(cmds...)
	case statusMsg:
		if msg.jobID != m.jobID {
			return m, nil
		}
		jobID := m.jobID
		poll := tea.Tick(pollInterval, func(time.Time) tea.Msg { return pollMsg{jobID: jobID} })
		if msg.err != nil {
			if transient(m.ctx, msg.err) && m.pollFailures < maxPollFailures {
				// The job is still running; one bad poll is no reason to drop it.
				m.pollFailures++
				return m, poll
			}
			m.endAsk("failed after")
			m.fail(msg.err)
			return m, nil
		}
		m.pollFailures = 0
		if !msg.st.Terminal() {
			if m.stall.stalled(msg.st, time.Now()) {
				m.endAsk("stopped after")
				m.fail(stalledError())
				return m, m.cancelJob(jobID)
			}
			if !m.cancelRequested {
				m.progress = msg.st.ProgressMessage()
			}
			return m, poll
		}
		if msg.st.State == StateComplete {
			m.progress = "reading the answer"
			return m, m.fetchResult(m.jobID)
		}
		if msg.st.State == StateCancelled {
			if m.cancelRequested {
				m.session.Abandon()
			}
			m.endAsk("cancelled after")
		} else {
			m.endAsk("failed after")
		}
		m.add(m.session.Finished(msg.st)...)
		return m, nil
	case pollMsg:
		if msg.jobID != m.jobID {
			return m, nil
		}
		return m, m.fetchStatus(m.jobID)
	case resultMsg:
		if msg.jobID != m.jobID {
			return m, nil
		}
		if msg.err != nil {
			m.endAsk("failed after")
			m.fail(msg.err)
			return m, nil
		}
		m.endAsk("answered in")
		m.add(m.session.Completed(msg.res)...)
		return m, nil
	case cancelledMsg:
		if msg.err != nil {
			m.cancelRequested = false
			m.fail(msg.err)
		}
		return m, nil

	case modelsMsg:
		m.loading = ""
		if msg.err != nil {
			m.pendingPrompt = ""
			m.fail(msg.err)
			return m, nil
		}
		if msg.arg == "" {
			if len(msg.models) == 0 {
				m.pendingPrompt = ""
				m.fail(errors.New("no explorable models"))
				return m, nil
			}
			m.picker = newModelPicker(msg.models, m.session.Model, m.dark, m.width, m.height)
			return m, nil
		}
		model, ok := MatchModel(msg.models, msg.arg)
		if !ok {
			m.fail(fmt.Errorf("no model matches '%s'", msg.arg))
			return m, nil
		}
		return m, m.chooseModel(model)
	case conversationsMsg:
		m.loading = ""
		if msg.err != nil {
			m.fail(msg.err)
			return m, nil
		}
		if len(msg.convs) == 0 {
			m.add(Block{Kind: BlockNote, Text: "no conversations"})
			return m, nil
		}
		if msg.arg == "" {
			m.picker = newConversationPicker(msg.convs, m.dark, m.width, m.height)
			return m, nil
		}
		n, err := strconv.Atoi(msg.arg)
		if err != nil || n < 1 || n > len(msg.convs) {
			m.fail(errors.New("not a valid number"))
			return m, nil
		}
		m.loading = "resuming conversation"
		return m, m.fetchResume(msg.convs[n-1].ID)
	case resumedMsg:
		m.loading = ""
		if msg.err != nil {
			m.fail(msg.err)
			return m, nil
		}
		m.blocks = nil
		m.add(m.session.Resume(msg.r)...)
		return m, m.fetchModelName()
	case branchMsg:
		m.loading = ""
		switch {
		case msg.err != nil:
			m.fail(msg.err)
		case msg.model == m.session.Model:
			m.add(m.session.SetBranch(msg.branch))
		}
		return m, nil
	case topicMsg:
		m.loading = ""
		switch {
		case msg.err != nil:
			m.fail(msg.err)
		case msg.model == m.session.Model:
			m.add(m.session.SetTopic(msg.name))
		}
		return m, nil
	case modelNameMsg:
		if msg.name != "" && msg.id == m.session.Model && m.session.ModelName == "" {
			m.session.ModelName = msg.name
			m.session.save()
		}
		return m, nil
	}

	// Anything else belongs to whichever is taking input: an open picker
	// (the matches for its filter) or the input box (cursor blink, paste).
	if m.picker != nil {
		var cmd tea.Cmd
		m.picker.list, cmd = m.picker.list.Update(msg)
		return m, cmd
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.fitInput()
	return m, cmd
}

// key handles a key press while no picker is open.
func (m *tui) key(msg tea.KeyPressMsg) tea.Cmd {
	if cmd, ok := m.menuKey(msg); ok {
		return cmd
	}
	switch msg.String() {
	case "ctrl+d":
		return tea.Quit
	case "ctrl+c":
		switch {
		case m.asking:
			return m.requestCancel()
		case m.input.Value() != "":
			m.setInput("")
			return nil
		}
		return tea.Quit
	case "esc":
		if m.asking {
			return m.requestCancel()
		}
		return nil
	case "enter":
		return m.enter()
	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.view, cmd = m.view.Update(msg)
		return cmd
	case "up", "down":
		if m.input.Height() <= 1 {
			m.recall(msg.String() == "up")
			return nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.fitInput()
	return cmd
}

// enter sends the input, unless it ends in a backslash, which continues it
// on a new line.
func (m *tui) enter() tea.Cmd {
	value := m.input.Value()
	if cont, ok := strings.CutSuffix(value, `\`); ok {
		m.setInput(cont + "\n")
		return nil
	}
	line := strings.TrimSpace(value)
	if line == "" {
		return nil
	}
	if m.busy() && line != "/cancel" && line != "/exit" && line != "/quit" {
		return nil
	}
	m.remember(line)
	m.setInput("")
	if strings.HasPrefix(line, "/") {
		if out, ok := m.session.Command(line); ok {
			return m.run(out)
		}
	}
	return m.ask(line)
}

// run applies a slash command's outcome.
func (m *tui) run(out Outcome) tea.Cmd {
	if out.Action == ActNew {
		m.blocks = nil
	}
	m.add(out.Blocks...)
	switch out.Action {
	case ActQuit:
		return tea.Quit
	case ActHistory:
		m.blocks = nil
		m.add(m.session.History()...)
	case ActCancel:
		if m.asking {
			return m.requestCancel()
		}
		m.add(Block{Kind: BlockNote, Text: "no job is running"})
	case ActModel:
		m.loading = "loading models"
		return m.fetchModels(out.Arg)
	case ActBranch:
		m.loading = "checking branch"
		return m.fetchBranch(out.Arg)
	case ActTopic:
		m.loading = "checking topic"
		return m.fetchTopic(out.Arg)
	case ActResume:
		if _, err := strconv.Atoi(out.Arg); out.Arg == "" || err == nil {
			m.loading = "loading conversations"
			return m.fetchConversations(out.Arg)
		}
		m.loading = "resuming conversation"
		return m.fetchResume(out.Arg)
	}
	return nil
}

// ask sends a prompt to Omni, picking a model first when none is set.
func (m *tui) ask(prompt string) tea.Cmd {
	if m.session.Model == "" {
		m.pendingPrompt = prompt
		m.loading = "loading models"
		return m.fetchModels("")
	}
	req, notes, err := m.session.Prepare(prompt)
	if err != nil {
		m.fail(err)
		return nil
	}
	m.prompt = req.Prompt
	m.add(Block{Kind: BlockUser, Text: req.Prompt})
	for _, n := range notes {
		m.add(Block{Kind: BlockNote, Text: n})
	}
	m.asking, m.jobID, m.cancelRequested = true, "", false
	m.pollFailures, m.outcome, m.stall = 0, "", stallWatch{}
	m.progress, m.started = "sending", time.Now()
	m.view.GotoBottom()
	return m.submit(req)
}

func (m *tui) requestCancel() tea.Cmd {
	if m.cancelRequested {
		return nil
	}
	m.cancelRequested = true
	m.progress = "cancelling"
	if m.jobID == "" {
		// Not submitted yet: the cancel goes out when the job id arrives.
		return nil
	}
	return m.cancelJob(m.jobID)
}

// endAsk marks the question in flight as over. how words the outcome shown
// with the time it took ("answered in"), or is "" to show none.
func (m *tui) endAsk(how string) {
	m.asking, m.jobID, m.cancelRequested, m.progress = false, "", false, ""
	m.outcome = ""
	if how != "" {
		m.outcome = how + " " + elapsed(time.Since(m.started))
	}
}

func (m *tui) chooseModel(model Model) tea.Cmd {
	m.add(m.session.SetModel(model.ID, model.Name))
	if prompt := m.pendingPrompt; prompt != "" {
		m.pendingPrompt = ""
		return m.ask(prompt)
	}
	return nil
}

// add appends blocks to the transcript, following it to the bottom unless
// the user has scrolled up.
func (m *tui) add(blocks ...Block) {
	m.blocks = append(m.blocks, blocks...)
	m.refresh()
}

func (m *tui) fail(err error) {
	if m.ctx.Err() != nil {
		return // leaving: a request cut short is not worth reporting
	}
	m.add(Block{Kind: BlockError, Text: err.Error()})
}

// remember adds an input to the history, in memory and on disk.
func (m *tui) remember(line string) {
	if n := len(m.history); n == 0 || m.history[n-1] != line {
		m.history = append(m.history, line)
	}
	m.histPos, m.draft = len(m.history), ""
	if m.session.Store != nil {
		_ = m.session.Store.AppendHistory(line)
	}
}

// recall steps through past inputs, keeping what was being typed as the
// newest entry.
func (m *tui) recall(older bool) {
	// A recalled command is shown as it was sent, without the menu, so Up
	// and Down keep walking the history.
	defer func() {
		m.menuClosed = m.input.Value()
		m.fitInput()
	}()
	switch {
	case older && m.histPos > 0:
		if m.histPos == len(m.history) {
			m.draft = m.input.Value()
		}
		m.histPos--
		m.setInput(m.history[m.histPos])
	case !older && m.histPos < len(m.history):
		m.histPos++
		if m.histPos == len(m.history) {
			m.setInput(m.draft)
		} else {
			m.setInput(m.history[m.histPos])
		}
	}
}

func (m *tui) setInput(value string) {
	m.input.SetValue(value)
	m.fitInput()
}

// fitInput gives the conversation the rows the input box, which sizes
// itself to its content, isn't using.
func (m *tui) fitInput() {
	if value := m.input.Value(); m.menuFor != value {
		m.menuFor, m.menuSel = value, 0
		if value != m.menuClosed {
			m.menuClosed = ""
		}
	}
	if m.input.Height() != m.inputRows || m.menuHeight() != m.menuRows {
		m.layout()
	}
}

// layout sizes the transcript and input to the window.
func (m *tui) layout() {
	if m.width == 0 {
		return
	}
	m.input.SetWidth(m.width)
	// Below the transcript: the status line, the command menu when it is
	// open, a rule either side of the input, the footer, and the padding
	// under it.
	m.view.SetWidth(m.width)
	m.inputRows = m.input.Height()
	m.menuRows = m.menuHeight()
	m.view.SetHeight(max(m.height-m.inputRows-m.menuRows-4-m.bottomPad(), 1))
	if m.picker != nil {
		m.picker.resize(m.width, m.height)
	}
	m.refresh()
}

// refresh re-renders the transcript at the current width.
func (m *tui) refresh() {
	follow := m.view.AtBottom()
	parts := make([]string, len(m.blocks))
	for i, b := range m.blocks {
		parts[i] = b.Render(m.width)
	}
	m.view.SetContent(strings.Join(parts, "\n\n"))
	if follow {
		m.view.GotoBottom()
	}
}
