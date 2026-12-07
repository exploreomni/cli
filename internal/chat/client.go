// Package chat is an interactive conversation with Omni AI over the AI job
// endpoints: submit a prompt, poll the job, show its answer and result rows.
package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/exploreomni/omni-cli/internal/auth"
	"github.com/exploreomni/omni-cli/internal/config"
	"github.com/exploreomni/omni-cli/internal/output"
)

// Job states. A job in a terminal state never changes again.
const (
	StateComplete  = "COMPLETE"
	StateFailed    = "FAILED"
	StateCancelled = "CANCELLED"
)

// Resolver returns the token and base URL to call the API with. It is called
// again after a 401, so a session outliving its access token picks up a
// refreshed one.
type Resolver func() (*config.ResolvedConfig, error)

// Client calls the Omni API endpoints a chat needs.
type Client struct {
	resolve Resolver

	mu  sync.Mutex
	cfg *config.ResolvedConfig
}

// NewClient returns a client that authenticates with what resolve returns.
func NewClient(resolve Resolver) *Client {
	return &Client{resolve: resolve}
}

// APIError is a response with an HTTP status of 400 or above.
type APIError struct {
	Status int
	Detail string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s (HTTP %d)", e.Detail, e.Status)
}

// maxPollFailures is how many status requests in a row can fail before a
// running job is given up on.
const maxPollFailures = 5

// transient reports whether a failed request is worth repeating: the network
// dropped, the server had a problem, or it asked the client to slow down or
// try again (429, 408), as opposed to the API refusing the request.
func transient(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status >= 500 ||
			apiErr.Status == http.StatusTooManyRequests ||
			apiErr.Status == http.StatusRequestTimeout
	}
	return true
}

// requestTimeout bounds one request, reply included, so a connection that
// has gone dead fails like any other network error instead of hanging.
var requestTimeout = 2 * time.Minute

// stallTimeout is how long a running job can go without its status changing
// before it is given up on. A job has no time limit of its own, so the wait
// is bounded by signs of life instead: its state, its record's updatedAt and
// its progress all count.
var stallTimeout = 10 * time.Minute

// errStalled reports a job given up on because its status stopped changing.
var errStalled = errors.New("the job reported nothing new")

// stallWatch tracks when a running job's status last changed.
type stallWatch struct {
	seen  string
	since time.Time
}

// stalled records a status read at now and reports whether the job has gone
// stallTimeout without a change.
func (w *stallWatch) stalled(st *JobStatus, now time.Time) bool {
	sig := st.State + "\x00" + st.UpdatedAt
	if p := st.Progress; p != nil {
		sig += "\x00" + p.UpdatedAt + "\x00" + strconv.Itoa(p.Iteration) + "\x00" + p.Message
	}
	if w.since.IsZero() || sig != w.seen {
		w.seen, w.since = sig, now
		return false
	}
	return now.Sub(w.since) >= stallTimeout
}

// stalledError words errStalled for the user.
func stalledError() error {
	return fmt.Errorf("%w for %s: stopped waiting and asked Omni to cancel it", errStalled, elapsed(stallTimeout))
}

// Attachment is an image or PDF sent with a prompt.
type Attachment struct {
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
	Name     string `json:"name,omitempty"`
}

// SubmitRequest is the body of a new AI job.
type SubmitRequest struct {
	ModelID        string       `json:"modelId"`
	Prompt         string       `json:"prompt"`
	ConversationID string       `json:"conversationId,omitempty"`
	TopicName      string       `json:"topicName,omitempty"`
	BranchID       string       `json:"branchId,omitempty"`
	Attachments    []Attachment `json:"attachments,omitempty"`
}

// SubmitResponse identifies the job a submit created and its conversation.
type SubmitResponse struct {
	JobID          string `json:"jobId"`
	ConversationID string `json:"conversationId"`
	OmniChatURL    string `json:"omniChatUrl"`
}

// JobStatus is a job's state while it runs and once it has finished.
type JobStatus struct {
	State     string `json:"state"`
	UpdatedAt string `json:"updatedAt"`
	Progress  *struct {
		Message   string `json:"message"`
		Iteration int    `json:"iteration"`
		UpdatedAt string `json:"updatedAt"`
	} `json:"progress"`
	Error     *JobError `json:"error"`
	ModelID   string    `json:"modelId"`
	BranchID  string    `json:"branchId"`
	TopicName string    `json:"topicName"`
}

// Terminal reports whether the job has finished, successfully or not.
func (s *JobStatus) Terminal() bool {
	return s.State == StateComplete || s.State == StateFailed || s.State == StateCancelled
}

// ProgressMessage is what the job says it is doing, or its state when it
// reports no progress.
func (s *JobStatus) ProgressMessage() string {
	if s.Progress != nil && s.Progress.Message != "" {
		return s.Progress.Message
	}
	return strings.ToLower(s.State)
}

// JobError is why a job failed.
type JobError struct {
	Message string          `json:"message"`
	Detail  json.RawMessage `json:"detail"`
}

// JobResult is a completed job's answer and the actions it took to reach it.
type JobResult struct {
	Message       json.RawMessage `json:"message"`
	ResultSummary json.RawMessage `json:"resultSummary"`
	Topic         string          `json:"topic"`
	OmniChatURL   string          `json:"omniChatUrl"`
	Actions       []struct {
		Result json.RawMessage `json:"result"`
	} `json:"actions"`
}

// QueryResult is the outcome of an action that ran a query.
type QueryResult struct {
	Query         json.RawMessage `json:"query"`
	CSVResult     string          `json:"csvResult"`
	QueryName     string          `json:"queryName"`
	TotalRowCount json.RawMessage `json:"totalRowCount"`
}

// Answer is the job's markdown answer: its message, else its summary.
func (r *JobResult) Answer() string {
	for _, raw := range []json.RawMessage{r.Message, r.ResultSummary} {
		if s := textOf(raw); s != "" {
			return s
		}
	}
	return "(no message)"
}

// Queries returns the results of the actions that ran a query, in order.
func (r *JobResult) Queries() []QueryResult {
	var out []QueryResult
	for _, a := range r.Actions {
		var q QueryResult
		if json.Unmarshal(a.Result, &q) != nil || !present(q.Query) {
			continue
		}
		out = append(out, q)
	}
	return out
}

// LastCSV is the result rows of the last query that returned any, as CSV.
func (r *JobResult) LastCSV() string {
	qs := r.Queries()
	for i := len(qs) - 1; i >= 0; i-- {
		if qs[i].CSVResult != "" {
			return qs[i].CSVResult
		}
	}
	return ""
}

// ConversationSummary is one row of the conversations list.
type ConversationSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	LastPrompt string `json:"lastPrompt"`
	CreatedAt  string `json:"createdAt"`
	UpdatedAt  string `json:"updatedAt"`
}

// Label is the conversation's name, else its most recent prompt, on one line.
// The list carries no earlier prompts, so a conversation with several
// questions is known by its latest.
func (c ConversationSummary) Label() string {
	label := c.Name
	if label == "" {
		label = c.LastPrompt
	}
	return output.SingleLine(label)
}

// Conversation is a conversation with its messages, oldest first.
type Conversation struct {
	ID       string    `json:"id"`
	Messages []Message `json:"messages"`
}

// Message is one turn of a conversation.
type Message struct {
	Role        string `json:"role"`
	Text        string `json:"text"`
	JobID       string `json:"jobId"`
	OmniChatURL string `json:"omniChatUrl"`
}

// Model is a model a chat can ask questions of.
type Model struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	DeletedAt *string `json:"deletedAt"`
}

// Label is the model's name, or a placeholder when it has none.
func (m Model) Label() string {
	if m.Name == "" {
		return "(unnamed)"
	}
	return output.SingleLine(m.Name)
}

// Topic is one of a model's topics.
type Topic struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// Topics lists a model's topics, as they are on the branch when one is given.
func (c *Client) Topics(ctx context.Context, modelID, branchID string) ([]Topic, error) {
	path := "/api/v1/models/" + url.PathEscape(modelID) + "/topic"
	if branchID != "" {
		path += "?" + url.Values{"branch_id": {branchID}}.Encode()
	}
	var out struct {
		Topics []Topic `json:"topics"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Topics, nil
}

// Branch is one of a model's active branches. OrgBranchID is the org-wide
// branch it belongs to, when it belongs to one.
type Branch struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	OrgBranchID string `json:"orgBranchId"`
}

// Branches lists a model's active branches.
func (c *Client) Branches(ctx context.Context, modelID string) ([]Branch, error) {
	var out struct {
		Records []struct {
			ID       string   `json:"id"`
			Branches []Branch `json:"branches"`
		} `json:"records"`
	}
	q := url.Values{"modelId": {modelID}, "include": {"activeBranches"}}
	if err := c.do(ctx, http.MethodGet, "/api/v1/models?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	for _, m := range out.Records {
		if m.ID == modelID {
			return m.Branches, nil
		}
	}
	return nil, fmt.Errorf("model %s was not returned with its branches", modelID)
}

// Submit starts an AI job for a prompt.
func (c *Client) Submit(ctx context.Context, req SubmitRequest) (*SubmitResponse, error) {
	var out SubmitResponse
	if err := c.do(ctx, http.MethodPost, "/api/v1/ai/jobs", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Status fetches a job's current state.
func (c *Client) Status(ctx context.Context, jobID string) (*JobStatus, error) {
	var out JobStatus
	if err := c.do(ctx, http.MethodGet, "/api/v1/ai/jobs/"+url.PathEscape(jobID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Result fetches a completed job's answer.
func (c *Client) Result(ctx context.Context, jobID string) (*JobResult, error) {
	var out JobResult
	if err := c.do(ctx, http.MethodGet, "/api/v1/ai/jobs/"+url.PathEscape(jobID)+"/result", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Cancel asks a running job to stop.
func (c *Client) Cancel(ctx context.Context, jobID string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/ai/jobs/"+url.PathEscape(jobID)+"/cancel", nil, nil)
}

// Conversations lists the most recently updated conversations.
func (c *Client) Conversations(ctx context.Context, pageSize int) ([]ConversationSummary, error) {
	var out struct {
		Records []ConversationSummary `json:"records"`
	}
	path := fmt.Sprintf("/api/v1/ai/conversations?pageSize=%d", pageSize)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Records, nil
}

// Conversation fetches one conversation with its messages.
func (c *Client) Conversation(ctx context.Context, id string) (*Conversation, error) {
	var out Conversation
	if err := c.do(ctx, http.MethodGet, "/api/v1/ai/conversations/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// A listing of models asks for the largest page the API serves and follows at
// most maxModelPages of them.
const (
	modelPageSize = 100
	maxModelPages = 20
)

// FindModel looks up one explorable model by its ID, reporting whether there
// is one.
func (c *Client) FindModel(ctx context.Context, id string) (Model, bool, error) {
	var out struct {
		Records []Model `json:"records"`
	}
	q := url.Values{"modelId": {id}, "explorable": {"true"}}
	if err := c.do(ctx, http.MethodGet, "/api/v1/models?"+q.Encode(), nil, &out); err != nil {
		return Model{}, false, err
	}
	for _, m := range out.Records {
		if m.ID == id && m.DeletedAt == nil {
			return m, true, nil
		}
	}
	// A reply without the model is not taken as proof it does not exist.
	models, err := c.Models(ctx)
	if err != nil {
		return Model{}, false, err
	}
	for _, m := range models {
		if m.ID == id {
			return m, true, nil
		}
	}
	return Model{}, false, nil
}

// Models lists the models that can be explored directly, deleted ones left out.
func (c *Client) Models(ctx context.Context) ([]Model, error) {
	var models []Model
	cursor := ""
	for page := 0; page < maxModelPages; page++ {
		q := url.Values{"explorable": {"true"}, "pageSize": {strconv.Itoa(modelPageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var out struct {
			Records  []Model `json:"records"`
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				NextCursor  string `json:"nextCursor"`
			} `json:"pageInfo"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/models?"+q.Encode(), nil, &out); err != nil {
			return nil, err
		}
		for _, m := range out.Records {
			if m.DeletedAt == nil {
				models = append(models, m)
			}
		}
		if !out.PageInfo.HasNextPage || out.PageInfo.NextCursor == "" {
			break
		}
		cursor = out.PageInfo.NextCursor
	}
	return models, nil
}

// config returns the resolved config, resolving it on first use or when
// refresh asks for a new one.
func (c *Client) config(refresh bool) (*config.ResolvedConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg == nil || refresh {
		cfg, err := c.resolve()
		if err != nil {
			return nil, err
		}
		c.cfg = cfg
	}
	return c.cfg, nil
}

// do sends one request and decodes a 2xx JSON body into out. A 401 is retried
// once with a freshly resolved token.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		cfg, err := c.config(attempt > 0)
		if err != nil {
			return err
		}
		reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		status, data, err := send(reqCtx, cfg, method, path, body)
		cancel()
		if err != nil {
			return err
		}
		if status == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if status >= 400 {
			return &APIError{Status: status, Detail: output.SingleLine(output.ErrorDetail(rawJSON(data), data, status))}
		}
		if out == nil || len(bytes.TrimSpace(data)) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decoding response from %s: %w", path, err)
		}
		return nil
	}
}

func send(ctx context.Context, cfg *config.ResolvedConfig, method, path string, body []byte) (int, []byte, error) {
	resp, err := auth.DoContext(ctx, cfg, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("reading response: %w", err)
	}
	return resp.StatusCode, data, nil
}

// rawJSON returns data as raw JSON, or nil when it is not a JSON value.
func rawJSON(data []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(data)
	if !present(trimmed) || !json.Valid(trimmed) {
		return nil
	}
	return json.RawMessage(trimmed)
}

// present reports whether a raw JSON value is there and not null.
func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// textOf returns a raw JSON value as text: a string as itself, anything else
// as indented JSON, and a missing or null value as "".
func textOf(raw json.RawMessage) string {
	if !present(raw) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") != nil {
		return string(raw)
	}
	return buf.String()
}
