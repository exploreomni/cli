package chat

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/exploreomni/omni-cli/internal/output"
)

// pollInterval is how often a running job's status is fetched.
var pollInterval = 2 * time.Second

// retrying is shown while status requests for a running job are failing.
const retrying = "connection problem, retrying"

// cancelTimeout bounds the request that cancels a job on the way out.
const cancelTimeout = 10 * time.Second

// How many recent conversations /resume offers: a screenful when they are
// printed as a list, and the most the API returns in one page when they go
// into a picker that scrolls and filters.
const (
	conversationPageSize = 20
	pickerPageSize       = 100
)

// displayZone is the time zone timestamps are shown in.
var displayZone = time.Local

// ErrAskFailed reports that at least one question in a line-mode run did not
// get an answer. The reason was already written to the error stream.
var ErrAskFailed = errors.New("a question was not answered")

// Lines is a chat read line by line from a stream: the front end used when
// input or output is not a terminal. Every input line is a message or a
// command, so nothing is asked for interactively. Answers and the output of
// commands go to Out; notes, progress and errors go to Err.
type Lines struct {
	Session *Session
	Client  *Client
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
	// Styled renders answers for a terminal Width columns wide; unstyled, an
	// answer is written as the markdown it arrived as.
	Styled bool
	Width  int
	in     *bufio.Reader
	failed bool
}

// Run reads prompts and commands until the input ends or a command quits.
// It returns ErrAskFailed if any question went unanswered.
func (l *Lines) Run(ctx context.Context) error {
	l.in = bufio.NewReader(l.In)
	for ctx.Err() == nil {
		line, ok := l.read()
		if !ok {
			break
		}
		if line == "" {
			continue
		}
		if quit := l.handle(ctx, line); quit {
			break
		}
	}
	if l.failed {
		return ErrAskFailed
	}
	return nil
}

// Resume makes the conversation id names current before the first line is
// read. It reports whether that worked; the reason it did not was written to
// the error stream.
func (l *Lines) Resume(ctx context.Context, id string) bool {
	l.resume(ctx, id)
	return !l.failed
}

// read returns the next input, joining lines that end in a backslash.
func (l *Lines) read() (string, bool) {
	var parts []string
	for {
		line, err := l.in.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if cont, more := strings.CutSuffix(line, `\`); more && err == nil {
			parts = append(parts, cont)
			continue
		}
		parts = append(parts, line)
		text := strings.TrimSpace(strings.Join(parts, "\n"))
		return text, err == nil || text != ""
	}
}

// handle runs one input and reports whether the chat should end.
func (l *Lines) handle(ctx context.Context, line string) bool {
	if strings.HasPrefix(line, "/") {
		if out, ok := l.Session.Command(line); ok {
			l.show(out.Blocks...)
			switch out.Action {
			case ActQuit:
				return true
			case ActModel:
				l.model(ctx, out.Arg)
			case ActResume:
				l.resume(ctx, out.Arg)
			case ActBranch:
				b, err := ResolveBranch(ctx, l.Client, l.Session.Model, out.Arg)
				if err != nil {
					l.fail(err)
				} else {
					l.show(l.Session.SetBranch(b))
				}
			case ActTopic:
				name, err := ResolveTopic(ctx, l.Client, l.Session.Model, l.Session.Branch, out.Arg)
				if err != nil {
					l.fail(err)
				} else {
					l.show(l.Session.SetTopic(name))
				}
			case ActHistory:
				l.show(l.Session.History()...)
			case ActCancel:
				if err := l.Client.Cancel(ctx, out.Arg); err != nil {
					l.fail(err)
				} else {
					l.show(Block{Kind: BlockNote, Text: "cancel requested for " + out.Arg})
				}
			}
			return false
		}
	}
	l.ask(ctx, line)
	return false
}

func (l *Lines) ask(ctx context.Context, prompt string) {
	if l.Session.Model == "" {
		l.fail(errors.New("no model selected: pass -m <model ID or name>, or send /model <ID or name> first"))
		return
	}
	req, notes, err := l.Session.Prepare(prompt)
	if err != nil {
		l.fail(err)
		return
	}
	for _, n := range notes {
		l.show(Block{Kind: BlockNote, Text: n})
	}
	sub, err := l.Client.Submit(ctx, req)
	if err != nil {
		l.fail(err)
		return
	}
	l.Session.Submitted(req.Prompt, sub)

	st, err := l.wait(ctx, sub.JobID)
	if err != nil {
		if ctx.Err() != nil {
			// Interrupted: stop the job rather than leave it running unseen.
			stop, cancel := context.WithTimeout(context.Background(), cancelTimeout)
			defer cancel()
			_ = l.Client.Cancel(stop, sub.JobID)
			l.Session.Abandon()
			l.show(Block{Kind: BlockNote, Text: "cancelled"})
			l.failed = true
			return
		}
		if errors.Is(err, errStalled) {
			stop, cancel := context.WithTimeout(ctx, cancelTimeout)
			defer cancel()
			_ = l.Client.Cancel(stop, sub.JobID)
		}
		l.fail(err)
		return
	}
	if st.State != StateComplete {
		l.failed = true
		l.show(l.Session.Finished(st)...)
		return
	}
	res, err := l.Client.Result(ctx, sub.JobID)
	if err != nil {
		l.fail(err)
		return
	}
	l.show(l.Session.Completed(res)...)
}

// wait polls a job until it finishes, writing each new progress message.
func (l *Lines) wait(ctx context.Context, jobID string) (*JobStatus, error) {
	last, failures := "", 0
	var watch stallWatch
	for {
		st, err := l.Client.Status(ctx, jobID)
		switch {
		case err == nil:
			failures = 0
			if st.Terminal() {
				return st, nil
			}
			if watch.stalled(st, time.Now()) {
				return nil, stalledError()
			}
			if msg := st.ProgressMessage(); msg != last {
				fmt.Fprintln(l.Err, output.SingleLine(msg))
				last = msg
			}
		case transient(ctx, err) && failures < maxPollFailures:
			// The job is still running; one bad poll is no reason to drop it.
			if failures++; last != retrying {
				fmt.Fprintln(l.Err, retrying)
				last = retrying
			}
		default:
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// model switches to the model arg names by number, ID or name, or lists the
// models when arg is empty.
func (l *Lines) model(ctx context.Context, arg string) {
	models, err := l.Client.Models(ctx)
	if err != nil {
		l.fail(err)
		return
	}
	if arg == "" {
		if len(models) == 0 {
			l.fail(errors.New("no explorable models"))
			return
		}
		for i, m := range models {
			mark := " "
			if m.ID == l.Session.Model {
				mark = "*"
			}
			fmt.Fprintf(l.Out, "%s%3d  %s  %s\n", mark, i+1, m.Label(), output.SingleLine(m.ID))
		}
		return
	}
	m, ok := MatchModel(models, arg)
	if !ok {
		l.fail(fmt.Errorf("no model matches '%s'", arg))
		return
	}
	l.show(l.Session.SetModel(m.ID, m.Name))
}

// resume resumes the conversation arg names by id or by number in the recent
// list, or lists the recent ones when arg is empty.
func (l *Lines) resume(ctx context.Context, arg string) {
	id := arg
	if _, err := strconv.Atoi(arg); arg == "" || err == nil {
		convs, err := l.Client.Conversations(ctx, conversationPageSize)
		if err != nil {
			l.fail(err)
			return
		}
		if len(convs) == 0 {
			l.show(Block{Kind: BlockNote, Text: "no conversations"})
			return
		}
		if arg == "" {
			for i, c := range convs {
				fmt.Fprintf(l.Out, "%3d  %s  %s\n", i+1, output.SingleLine(shortTime(c.UpdatedAt)), truncate(c.Label(), 70))
			}
			return
		}
		n, err := strconv.Atoi(arg)
		if err != nil || n < 1 || n > len(convs) {
			l.fail(errors.New("not a valid number"))
			return
		}
		id = convs[n-1].ID
	}
	r, err := FetchResume(ctx, l.Client, id)
	if err != nil {
		l.fail(err)
		return
	}
	// The conversation so far is not repeated on output: /history prints it.
	blocks := l.Session.Resume(r)
	l.show(blocks[len(blocks)-1])
}

// show writes blocks: notes and errors to the error stream, answers and
// command output to output.
func (l *Lines) show(blocks ...Block) {
	for _, b := range blocks {
		w := l.Out
		if b.Kind == BlockError || b.Kind == BlockNote {
			w = l.Err
		}
		text := b.Plain()
		if l.Styled {
			text = b.Render(l.Width)
		}
		if b.Kind == BlockAnswer {
			text = "\n" + text + "\n"
		}
		fmt.Fprintln(w, text)
	}
}

func (l *Lines) fail(err error) {
	l.failed = true
	l.show(Block{Kind: BlockError, Text: err.Error()})
}

// shortTime shows an RFC 3339 timestamp as a local date and time to the
// minute. A timestamp in another form is shown cut to that length.
func shortTime(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.In(displayZone).Format("2006-01-02 15:04")
	}
	if len(ts) > 16 {
		ts = ts[:16]
	}
	return strings.Replace(ts, "T", " ", 1)
}

// truncate cuts s to at most n runes.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
