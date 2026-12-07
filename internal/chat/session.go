package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/atotto/clipboard"
)

// Command describes one slash command: its name, how it is written with its
// arguments, and what it does.
type Command struct {
	Name, Usage, Desc string
}

// Commands are the chat's slash commands, in the order they are listed.
var Commands = []Command{
	{"/help", "/help", "this list"},
	{"/new", "/new  (/clear)", "start a new conversation (keeps model, topic, branch)"},
	{"/resume", "/resume [n|id]", "pick a recent conversation, or resume one by number or id"},
	{"/history", "/history", "reprint the current conversation"},
	{"/copy", "/copy [n|sql|csv]", "copy the last answer (n = nth from last), its query or rows"},
	{"/queries", "/queries", "show the queries the last answer ran"},
	{"/csv", "/csv [path]", "print the last query's result rows, or write them to path"},
	{"/open", "/open", "print the conversation's link in Omni"},
	{"/model", "/model [n|id|name]", "pick an explorable model, or switch to one"},
	{"/topic", "/topic [name]", "scope questions to a topic, or show it ('/topic -' clears)"},
	{"/branch", "/branch [name|id]", "ask against a model branch, or show it ('/branch -' clears)"},
	{"/export", "/export [path]", "write the conversation as markdown"},
	{"/status", "/status", "show model, topic, branch, conversation, last job"},
	{"/cancel", "/cancel", "cancel the running job"},
	{"/exit", "/exit", "leave"},
}

// Help lists the commands a chat understands.
var Help = helpText()

func helpText() string {
	var b strings.Builder
	for _, c := range Commands {
		fmt.Fprintf(&b, "%-22s%s\n", c.Usage, c.Desc)
	}
	fmt.Fprintf(&b, "%-22sdrop or paste an image or PDF path into a message (up to %d, %d MB total)\n", "(attach files)", MaxAttachments, maxAttachMB)
	b.WriteString("Anything else is sent to Omni AI. End a line with \\ to continue on the next line.\n")
	b.WriteString("A leading /name that is not a command above is sent as a saved Omni skill.")
	return b.String()
}

// Action is what a slash command asks the front end to do beyond showing the
// command's output.
type Action int

const (
	// ActNone needs nothing more.
	ActNone Action = iota
	// ActQuit leaves the chat.
	ActQuit
	// ActModel switches model: to the one Arg names, or by asking when Arg is empty.
	ActModel
	// ActResume resumes a conversation: the one Arg names, or by asking when Arg is empty.
	ActResume
	// ActCancel cancels the job named by Arg.
	ActCancel
	// ActHistory shows the conversation again.
	ActHistory
	// ActNew clears what is shown: a new conversation has started.
	ActNew
	// ActBranch asks against the branch Arg names, once it is found among the
	// model's branches.
	ActBranch
	// ActTopic scopes questions to the topic Arg names, once it is found among
	// the model's topics.
	ActTopic
)

// Outcome is the result of running a slash command.
type Outcome struct {
	Action Action
	Arg    string
	Blocks []Block
}

// Turn is one message of the conversation, kept for /history and /export.
type Turn struct {
	Role string
	Text string
}

// Session is one chat: what it asks against, the conversation so far, and the
// last answer.
type Session struct {
	Scope

	// Profile keys the remembered scope; Store may be nil to remember nothing.
	Profile string
	Store   *Store
	// Clip copies text to the clipboard.
	Clip func(string) error

	Conv string
	// ConvURL is the conversation's page in the Omni app, when known.
	ConvURL    string
	LastJob    string
	LastResult *JobResult
	Answers    []string
	Transcript []Turn
}

// NewSession returns a session for a profile with its remembered scope loaded.
func NewSession(profile string, store *Store) *Session {
	key := profile
	if key == "" {
		key = "default"
	}
	s := &Session{Profile: key, Store: store, Clip: clipboard.WriteAll}
	if store != nil {
		s.Scope = store.Load(key)
	}
	return s
}

func (s *Session) save() {
	if s.Store != nil {
		_ = s.Store.Save(s.Profile, s.Scope)
	}
}

// SetModel switches the model. A conversation, a topic and a branch belong
// to their model, so switching to a different one starts a new conversation
// with no topic, on no branch.
func (s *Session) SetModel(id, name string) Block {
	if id != s.Model {
		s.reset()
		s.Topic, s.Branch = "", ""
	}
	s.Model, s.ModelName = id, name
	s.save()
	label := name
	if label == "" {
		label = id
	}
	return Block{Kind: BlockNote, Text: "model: " + label}
}

func (s *Session) reset() {
	s.Conv, s.ConvURL, s.Answers, s.Transcript, s.LastResult = "", "", nil, nil, nil
}

// MatchModel finds the model arg names: by id, by 1-based position in the
// list, or by name ignoring case.
func MatchModel(models []Model, arg string) (Model, bool) {
	for _, m := range models {
		if m.ID == arg {
			return m, true
		}
	}
	if n, err := strconv.Atoi(arg); err == nil && n >= 1 && n <= len(models) {
		return models[n-1], true
	}
	for _, m := range models {
		if strings.EqualFold(m.Name, arg) {
			return m, true
		}
	}
	return Model{}, false
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// maxNamed caps the topics or branches listed when a name matches none of
// them.
const maxNamed = 20

// named joins names for an error message, counting those past maxNamed.
func named(names []string) string {
	if more := len(names) - maxNamed; more > 0 {
		return strings.Join(names[:maxNamed], ", ") + fmt.Sprintf(", and %d more", more)
	}
	return strings.Join(names, ", ")
}

// ResolveBranch turns what the user gave for a branch into one of the model's
// active branches, matched by ID, by the ID of its org-wide branch, or by
// name ignoring case.
func ResolveBranch(ctx context.Context, c *Client, modelID, arg string) (Branch, error) {
	branches, err := c.Branches(ctx, modelID)
	if err != nil {
		return Branch{}, err
	}
	for _, b := range branches {
		if b.ID == arg || (b.OrgBranchID != "" && b.OrgBranchID == arg) {
			return b, nil
		}
	}
	for _, b := range branches {
		if strings.EqualFold(b.Name, arg) {
			return b, nil
		}
	}
	if len(branches) == 0 {
		return Branch{}, fmt.Errorf("no branch %q: this model has no active branches", arg)
	}
	names := make([]string, len(branches))
	for i, b := range branches {
		names[i] = b.Name
	}
	return Branch{}, fmt.Errorf("no branch %q on this model; its branches: %s", arg, named(names))
}

// SetBranch asks against a branch of the model.
func (s *Session) SetBranch(b Branch) Block {
	s.Branch = b.ID
	s.save()
	text := "branch: " + b.ID
	if b.Name != "" {
		text = fmt.Sprintf("branch: %s (%s)", b.Name, b.ID)
	}
	return Block{Kind: BlockNote, Text: text}
}

// ResolveTopic turns what the user gave for a topic into the name of one of
// the model's topics, matched by name or label ignoring case.
func ResolveTopic(ctx context.Context, c *Client, modelID, branchID, arg string) (string, error) {
	topics, err := c.Topics(ctx, modelID, branchID)
	if err != nil {
		return "", err
	}
	for _, t := range topics {
		if t.Name == arg {
			return t.Name, nil
		}
	}
	for _, t := range topics {
		if strings.EqualFold(t.Name, arg) || (t.Label != "" && strings.EqualFold(t.Label, arg)) {
			return t.Name, nil
		}
	}
	if len(topics) == 0 {
		return "", fmt.Errorf("no topic %q: this model has no topics", arg)
	}
	names := make([]string, len(topics))
	for i, t := range topics {
		names[i] = t.Name
	}
	return "", fmt.Errorf("no topic %q in this model; its topics: %s", arg, named(names))
}

// SetTopic scopes questions to a topic.
func (s *Session) SetTopic(name string) Block {
	s.Topic = name
	s.save()
	return Block{Kind: BlockNote, Text: "topic: " + name}
}

// ResolveModel turns what the user gave for a model into one of the
// explorable models, matched by ID or by name ignoring case.
func ResolveModel(ctx context.Context, c *Client, arg string) (Model, error) {
	if uuidRE.MatchString(arg) {
		m, ok, err := c.FindModel(ctx, arg)
		if err != nil {
			return Model{}, err
		}
		if !ok {
			return Model{}, fmt.Errorf("no explorable model with the ID or name %q", arg)
		}
		return m, nil
	}
	models, err := c.Models(ctx)
	if err != nil {
		return Model{}, err
	}
	for _, m := range models {
		if m.ID == arg || strings.EqualFold(m.Name, arg) {
			return m, nil
		}
	}
	return Model{}, fmt.Errorf("no explorable model with the ID or name %q", arg)
}

// Prepare builds the request for a prompt, loading any files it names. The
// notes describe what was attached.
func (s *Session) Prepare(prompt string) (SubmitRequest, []string, error) {
	if s.Model == "" {
		return SubmitRequest{}, nil, fmt.Errorf("no model selected: use /model to pick one")
	}
	text, files := ExtractAttachments(prompt)
	req := SubmitRequest{
		ModelID:        s.Model,
		Prompt:         text,
		ConversationID: s.Conv,
		TopicName:      s.Topic,
		BranchID:       s.Branch,
	}
	var notes []string
	if len(files) > 0 {
		var err error
		if req.Attachments, notes, err = LoadAttachments(files); err != nil {
			return SubmitRequest{}, nil, err
		}
		// A message that is only files still needs something to ask.
		rest := text
		for _, f := range files {
			rest = strings.Replace(rest, filepath.Base(f), "", 1)
		}
		if strings.TrimSpace(rest) == "" {
			req.Prompt = text + " (describe or analyze the attached file)"
			if len(files) > 1 {
				req.Prompt = text + " (describe or analyze the attached files)"
			}
		}
	}
	return req, notes, nil
}

// Submitted records that a prompt's job was started.
func (s *Session) Submitted(prompt string, resp *SubmitResponse) {
	s.Conv, s.LastJob = resp.ConversationID, resp.JobID
	if resp.OmniChatURL != "" {
		s.ConvURL = resp.OmniChatURL
	}
	s.Transcript = append(s.Transcript, Turn{Role: "user", Text: prompt})
}

// Abandon drops the prompt of a job that was cancelled before it answered.
func (s *Session) Abandon() {
	if n := len(s.Transcript); n > 0 && s.Transcript[n-1].Role == "user" {
		s.Transcript = s.Transcript[:n-1]
	}
}

// Completed records a job's answer and returns what to show for it.
func (s *Session) Completed(res *JobResult) []Block {
	s.LastResult = res
	if res.OmniChatURL != "" {
		s.ConvURL = res.OmniChatURL
	}
	answer := res.Answer()
	s.Answers = append(s.Answers, answer)
	s.Transcript = append(s.Transcript, Turn{Role: "assistant", Text: answer})
	var blocks []Block
	if res.Topic != "" && s.Topic == "" {
		blocks = append(blocks, Block{Kind: BlockNote, Text: "topic: " + res.Topic})
	}
	return append(blocks, Block{Kind: BlockAnswer, Text: answer, CSV: res.LastCSV(), URL: res.OmniChatURL})
}

// Finished turns a job's terminal status into what to show, for a job that
// did not complete. It returns nil for a completed job.
func (s *Session) Finished(st *JobStatus) []Block {
	switch st.State {
	case StateFailed:
		msg := "failed"
		if st.Error != nil {
			if st.Error.Message != "" {
				msg += ": " + st.Error.Message
			}
			if d := textOf(st.Error.Detail); d != "" {
				msg += "\n" + d
			}
		}
		return []Block{{Kind: BlockError, Text: msg}}
	case StateCancelled:
		return []Block{{Kind: BlockNote, Text: "cancelled"}}
	}
	return nil
}

// Resumed is a conversation fetched for resuming, with the scope and last
// answer of its most recent job when those could be read.
type Resumed struct {
	Conversation *Conversation
	LastJob      string
	Status       *JobStatus
	Result       *JobResult
}

// FetchResume loads a conversation and what its last job ran against.
func FetchResume(ctx context.Context, c *Client, id string) (*Resumed, error) {
	conv, err := c.Conversation(ctx, id)
	if err != nil {
		return nil, err
	}
	r := &Resumed{Conversation: conv}
	for _, m := range conv.Messages {
		if m.JobID != "" {
			r.LastJob = m.JobID
		}
	}
	if r.LastJob != "" {
		// Best effort: an old job's status or result may be gone, and only a
		// job that completed has a result.
		if st, err := c.Status(ctx, r.LastJob); err == nil {
			r.Status = st
			if st.State == StateComplete {
				if res, err := c.Result(ctx, r.LastJob); err == nil {
					r.Result = res
				}
			}
		}
	}
	return r, nil
}

// Resume makes a fetched conversation the current one and returns it for
// display.
func (s *Session) Resume(r *Resumed) []Block {
	s.reset()
	s.Conv = r.Conversation.ID
	for _, m := range r.Conversation.Messages {
		s.Transcript = append(s.Transcript, Turn{Role: m.Role, Text: m.Text})
		if m.Role == "assistant" {
			s.Answers = append(s.Answers, m.Text)
		}
		if m.OmniChatURL != "" {
			s.ConvURL = m.OmniChatURL
		}
	}
	if r.LastJob != "" {
		s.LastJob = r.LastJob
	}
	if st := r.Status; st != nil {
		if st.ModelID != "" && st.ModelID != s.Model {
			s.Model, s.ModelName = st.ModelID, ""
		}
		// The conversation continues against what its last job ran against.
		s.Topic, s.Branch = st.TopicName, st.BranchID
		s.save()
	}
	s.LastResult = r.Result
	return append(s.History(), Block{Kind: BlockNote, Text: "resumed " + s.Conv})
}

// History is the conversation so far as blocks.
func (s *Session) History() []Block {
	if len(s.Transcript) == 0 {
		return []Block{{Kind: BlockNote, Text: "empty conversation"}}
	}
	blocks := make([]Block, 0, len(s.Transcript))
	for _, t := range s.Transcript {
		kind := BlockAnswer
		if t.Role == "user" {
			kind = BlockUser
		}
		blocks = append(blocks, Block{Kind: kind, Text: t.Text})
	}
	return blocks
}

// Command runs a slash command. It reports false when the line is not one of
// the chat's commands, in which case it is sent to Omni as a prompt.
func (s *Session) Command(line string) (Outcome, bool) {
	cmd, arg, _ := strings.Cut(line, " ")
	arg = strings.TrimSpace(arg)
	note := func(format string, a ...any) Outcome {
		return Outcome{Blocks: []Block{{Kind: BlockNote, Text: fmt.Sprintf(format, a...)}}}
	}
	fail := func(format string, a ...any) Outcome {
		return Outcome{Blocks: []Block{{Kind: BlockError, Text: fmt.Sprintf(format, a...)}}}
	}
	show := func(text string) Outcome {
		return Outcome{Blocks: []Block{{Kind: BlockOutput, Text: text}}}
	}

	switch cmd {
	case "/exit", "/quit":
		return Outcome{Action: ActQuit}, true
	case "/help":
		return show(Help), true
	case "/new", "/clear":
		s.reset()
		out := note("new conversation")
		out.Action = ActNew
		return out, true
	case "/resume":
		return Outcome{Action: ActResume, Arg: arg}, true
	case "/history":
		return Outcome{Action: ActHistory}, true
	case "/model":
		return Outcome{Action: ActModel, Arg: arg}, true
	case "/cancel":
		if s.LastJob == "" {
			return note("no job to cancel"), true
		}
		return Outcome{Action: ActCancel, Arg: s.LastJob}, true
	case "/topic":
		switch {
		case arg == "-":
			s.Topic = ""
			s.save()
		case arg != "" && s.Model == "":
			return fail("no model selected: use /model to pick one before setting a topic"), true
		case arg != "":
			return Outcome{Action: ActTopic, Arg: arg}, true
		}
		return note("topic: %s", orDefault(s.Topic, "(auto)")), true
	case "/branch":
		switch {
		case arg == "-":
			s.Branch = ""
			s.save()
		case arg != "" && s.Model == "":
			return fail("no model selected: use /model to pick one before choosing a branch"), true
		case arg != "":
			return Outcome{Action: ActBranch, Arg: arg}, true
		}
		return note("branch: %s", orDefault(s.Branch, "(main)")), true
	case "/status":
		return show(s.status()), true
	case "/open":
		if s.ConvURL == "" {
			return note("no link for this conversation yet"), true
		}
		return show(s.ConvURL), true
	case "/queries":
		qs := s.queries()
		if len(qs) == 0 {
			return note("no queries in the last answer"), true
		}
		var b strings.Builder
		for i, q := range qs {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "%s (%s rows)\n%s", orDefault(q.QueryName, "query"), orDefault(textOf(q.TotalRowCount), "?"), indentJSON(q.Query))
		}
		return show(b.String()), true
	case "/csv":
		rows := s.lastCSV()
		switch {
		case rows == "":
			return note("no result rows in the last answer"), true
		case arg == "":
			return show(strings.TrimRight(rows, "\n")), true
		}
		if err := os.WriteFile(expandHome(arg), []byte(rows), 0o644); err != nil {
			return fail("%v", err), true
		}
		return note("wrote %s", arg), true
	case "/copy":
		return s.copy(arg), true
	case "/export":
		if len(s.Transcript) == 0 {
			return note("nothing to export"), true
		}
		path := arg
		if path == "" {
			path = "omni-chat-" + shortID(orDefault(s.Conv, "new")) + ".md"
		}
		if err := os.WriteFile(expandHome(path), []byte(s.Markdown()), 0o644); err != nil {
			return fail("%v", err), true
		}
		return note("wrote %s", path), true
	}
	return Outcome{}, false
}

func (s *Session) copy(arg string) Outcome {
	var text, missing string
	switch arg {
	case "sql":
		if qs := s.queries(); len(qs) > 0 {
			text = indentJSON(qs[len(qs)-1].Query)
		}
		missing = "no query to copy"
	case "csv":
		text, missing = s.lastCSV(), "no result rows to copy"
	default:
		n := 1
		if v, err := strconv.Atoi(arg); err == nil {
			n = v
		}
		if n >= 1 && n <= len(s.Answers) {
			text = s.Answers[len(s.Answers)-n]
		}
		missing = "no answer to copy"
	}
	if text == "" {
		return Outcome{Blocks: []Block{{Kind: BlockNote, Text: missing}}}
	}
	if err := s.Clip(text); err != nil {
		return Outcome{Blocks: []Block{{Kind: BlockError, Text: fmt.Sprintf("copying to the clipboard: %v", err)}}}
	}
	return Outcome{Blocks: []Block{{Kind: BlockNote, Text: fmt.Sprintf("copied %d characters", len([]rune(text)))}}}
}

// Markdown is the conversation as a markdown document.
func (s *Session) Markdown() string {
	var b strings.Builder
	for _, t := range s.Transcript {
		who := "Omni"
		if t.Role == "user" {
			who = "You"
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", who, t.Text)
	}
	return b.String()
}

func (s *Session) status() string {
	return strings.Join([]string{
		"model:        " + strings.TrimSpace(s.ModelName+" "+orDefault(s.Model, "(none)")),
		"topic:        " + orDefault(s.Topic, "(auto)"),
		"branch:       " + orDefault(s.Branch, "(main)"),
		"conversation: " + orDefault(s.Conv, "(new)"),
		"last job:     " + orDefault(s.LastJob, "-"),
	}, "\n")
}

func (s *Session) queries() []QueryResult {
	if s.LastResult == nil {
		return nil
	}
	return s.LastResult.Queries()
}

func (s *Session) lastCSV() string {
	if s.LastResult == nil {
		return ""
	}
	return s.LastResult.LastCSV()
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func indentJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") != nil {
		return string(raw)
	}
	return buf.String()
}
