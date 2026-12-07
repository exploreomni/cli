package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/exploreomni/omni-cli/internal/config"
)

// fakeAPI is an in-memory stand-in for the AI job endpoints. A job runs for
// `polls` status requests before reaching `final`.
type fakeAPI struct {
	t  *testing.T
	mu sync.Mutex

	polls     int
	final     string
	submitErr int
	unauth    int // answer this many requests with 401 first
	// statusErrs status requests are answered with statusErrCode first.
	statusErrs    int
	statusErrCode int
	// statusHangs makes status requests wait until the client gives up.
	statusHangs bool

	submits   []SubmitRequest
	statusHit int
	cancelled []string
	tokens    []string
	pageSizes []string // pageSize of each conversations list request
	// modelQueries is the query string of each models request.
	modelQueries []string
	// topicQueries is the query string of each topics request.
	topicQueries []string
	// ignoreModelFilter answers a modelId lookup with the unfiltered list.
	ignoreModelFilter bool
	resultHit         int
}

func (f *fakeAPI) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = append(f.tokens, r.Header.Get("Authorization"))
	if f.unauth > 0 {
		f.unauth--
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "expired"}})
		return
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == "POST" && r.URL.Path == "/api/v1/ai/jobs":
		if f.submitErr != 0 {
			w.WriteHeader(f.submitErr)
			reply(map[string]any{"detail": "An active job already exists for this conversation", "status": f.submitErr})
			return
		}
		var req SubmitRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.t.Errorf("decoding submit: %v", err)
		}
		f.submits = append(f.submits, req)
		w.WriteHeader(http.StatusCreated)
		reply(map[string]any{"jobId": "job-1", "conversationId": "conv-1"})
	case r.Method == "GET" && r.URL.Path == "/api/v1/ai/jobs/job-1":
		if f.statusHangs {
			f.statusHit++
			f.mu.Unlock()
			<-r.Context().Done()
			f.mu.Lock()
			return
		}
		if f.statusErrs > 0 {
			f.statusErrs--
			w.WriteHeader(f.statusErrCode)
			reply(map[string]any{"detail": "status unavailable", "status": f.statusErrCode})
			return
		}
		f.statusHit++
		if f.statusHit <= f.polls {
			reply(map[string]any{"state": "EXECUTING", "progress": map[string]any{"message": "Running query"}})
			return
		}
		st := map[string]any{"state": f.final, "modelId": "model-9", "branchId": nil, "topicName": "Orders"}
		if f.final == StateFailed {
			st["error"] = map[string]any{"message": "boom", "detail": "the warehouse said no"}
		}
		reply(st)
	case r.Method == "GET" && r.URL.Path == "/api/v1/ai/jobs/job-1/result":
		f.resultHit++
		reply(map[string]any{
			"message":     "There were **42** orders.",
			"topic":       "Orders",
			"omniChatUrl": "https://example.omniapp.co/chat/conv-1",
			"actions": []any{
				map[string]any{"type": "note", "result": "not a query"},
				map[string]any{"type": "generate_query", "result": map[string]any{
					"query": map[string]any{"table": "orders"}, "queryName": "Orders by day",
					"totalRowCount": 2, "csvResult": "Day,Orders\nMon,20\nTue,22\n",
				}},
			},
		})
	case r.Method == "POST" && r.URL.Path == "/api/v1/ai/jobs/job-1/cancel":
		f.cancelled = append(f.cancelled, "job-1")
		reply(map[string]any{"jobId": "job-1", "state": StateCancelled})
	case r.Method == "GET" && r.URL.Path == "/api/v1/ai/conversations":
		f.pageSizes = append(f.pageSizes, r.URL.Query().Get("pageSize"))
		reply(map[string]any{"records": []any{
			map[string]any{"id": "conv-1", "name": nil, "lastPrompt": "how many\norders", "createdAt": "2026-12-01T09:05:00Z", "updatedAt": "2026-12-01T10:20:30Z"},
		}})
	case r.Method == "GET" && r.URL.Path == "/api/v1/ai/conversations/conv-1":
		reply(map[string]any{"id": "conv-1", "messages": []any{
			map[string]any{"role": "user", "text": "how many orders", "jobId": nil},
			map[string]any{"role": "assistant", "text": "There were **42** orders.", "jobId": "job-1", "omniChatUrl": "https://example.omniapp.co/chat/conv-1"},
		}})
	case r.Method == "GET" && r.URL.Path == "/api/v1/models/model-1/topic":
		f.topicQueries = append(f.topicQueries, r.URL.RawQuery)
		reply(map[string]any{"success": true, "topics": []any{
			map[string]any{"name": "Orders", "label": "Order Facts", "base_view_name": "orders"},
			map[string]any{"name": "all_sales", "is_composite": true, "topics": []any{"Orders"}},
		}})
	case r.Method == "GET" && r.URL.Path == "/api/v1/models":
		f.modelQueries = append(f.modelQueries, r.URL.RawQuery)
		if id := r.URL.Query().Get("modelId"); id != "" && !f.ignoreModelFilter {
			records := []any{}
			if id == "model-1" {
				records = append(records, map[string]any{"id": "model-1", "name": "Sales", "deletedAt": nil, "branches": []any{
					map[string]any{"id": "b-1", "name": "fix-joins", "orgBranchId": "org-b-1", "modelKind": "BRANCH"},
					map[string]any{"id": "b-2", "name": "Q4", "orgBranchId": nil, "modelKind": "BRANCH"},
				}})
			}
			reply(map[string]any{"records": records, "pageInfo": map[string]any{"hasNextPage": false, "nextCursor": nil}})
			return
		}
		if q := r.URL.Query(); q.Get("modelId") == "" && (q.Get("explorable") != "true" || q.Get("pageSize") != "100") {
			f.t.Errorf("models list without explorable=true and pageSize=100: %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("cursor") == "" {
			reply(map[string]any{
				"records": []any{
					map[string]any{"id": "model-1", "name": "Sales", "deletedAt": nil},
					map[string]any{"id": "model-x", "name": "Gone", "deletedAt": "2026-01-01T00:00:00Z"},
				},
				"pageInfo": map[string]any{"hasNextPage": true, "nextCursor": "c2"},
			})
			return
		}
		reply(map[string]any{
			"records":  []any{map[string]any{"id": "model-2", "name": nil, "deletedAt": nil}},
			"pageInfo": map[string]any{"hasNextPage": false, "nextCursor": nil},
		})
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}
}

// newFake starts the fake API and returns it with a client pointed at it.
func newFake(t *testing.T) (*fakeAPI, *Client) {
	t.Helper()
	f := &fakeAPI{t: t, final: StateComplete}
	ts := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(ts.Close)
	n := 0
	return f, NewClient(func() (*config.ResolvedConfig, error) {
		n++
		return &config.ResolvedConfig{Token: "token-" + string(rune('0'+n)), BaseURL: ts.URL}, nil
	})
}

// Timestamps are shown in the local zone; the tests pin it.
func TestMain(m *testing.M) {
	displayZone = time.FixedZone("test", -8*60*60)
	os.Exit(m.Run())
}

func TestShortTime(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-04T20:47:01Z":     "2026-12-04 12:47",
		"2026-12-04T05:10:00.123Z": "2026-12-03 21:10",
		"2026-12-04 20:47:01+00":   "2026-12-04 20:47",
		"":                         "",
	} {
		if got := shortTime(in); got != want {
			t.Errorf("shortTime(%q) = %q, want %q", in, got, want)
		}
	}
}

func fastPolls(t *testing.T) {
	t.Helper()
	old := pollInterval
	pollInterval = time.Millisecond
	t.Cleanup(func() { pollInterval = old })
}

func TestClientModelsFollowsPagesAndSkipsDeleted(t *testing.T) {
	_, c := newFake(t)
	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "model-1" || models[1].ID != "model-2" {
		t.Fatalf("models = %+v, want model-1 and model-2", models)
	}
	if got := models[1].Label(); got != "(unnamed)" {
		t.Errorf("unnamed model label = %q", got)
	}
}

func TestClientFindModelAsksForOneModel(t *testing.T) {
	f, c := newFake(t)
	m, ok, err := c.FindModel(context.Background(), "model-1")
	if err != nil || !ok || m.Name != "Sales" {
		t.Fatalf("FindModel = %+v, %v, %v; want Sales", m, ok, err)
	}
	if len(f.modelQueries) != 1 || f.modelQueries[0] != "explorable=true&modelId=model-1" {
		t.Errorf("requests = %q, want one filtered by modelId", f.modelQueries)
	}

	// A reply that does not hold the model is not trusted: the listing is
	// searched.
	f.ignoreModelFilter = true
	if m, ok, err := c.FindModel(context.Background(), "model-1"); err != nil || !ok || m.Name != "Sales" {
		t.Errorf("FindModel with the filter ignored = %+v, %v, %v; want Sales", m, ok, err)
	}
	if _, ok, err := c.FindModel(context.Background(), "model-unknown"); err != nil || ok {
		t.Errorf("FindModel of an unknown model = %v, %v; want not found", ok, err)
	}
}

func TestStallWatch(t *testing.T) {
	var w stallWatch
	at := func(min int) time.Time { return time.Unix(0, 0).Add(time.Duration(min) * time.Minute) }
	running := func(progressAt string) *JobStatus {
		st := &JobStatus{State: "EXECUTING", UpdatedAt: "t0"}
		if progressAt != "" {
			st.Progress = &struct {
				Message   string `json:"message"`
				Iteration int    `json:"iteration"`
				UpdatedAt string `json:"updatedAt"`
			}{Message: "Running query", Iteration: 1, UpdatedAt: progressAt}
		}
		return st
	}
	steps := []struct {
		min  int
		st   *JobStatus
		want bool
	}{
		{0, &JobStatus{State: "QUEUED", UpdatedAt: "t0"}, false},
		{9, &JobStatus{State: "QUEUED", UpdatedAt: "t0"}, false},
		{12, running(""), false},   // a new state is a sign of life
		{21, running("p1"), false}, // so is progress
		{30, running("p2"), false}, // a long job that keeps reporting is waited for
		{39, running("p2"), false},
		{40, running("p2"), true}, // ten minutes with nothing new
	}
	for _, step := range steps {
		if got := w.stalled(step.st, at(step.min)); got != step.want {
			t.Errorf("at %dm: stalled = %v, want %v", step.min, got, step.want)
		}
	}
}

func TestLinesRequestsTimeOut(t *testing.T) {
	f, c := newFake(t)
	f.statusHangs = true
	old := requestTimeout
	requestTimeout = 20 * time.Millisecond
	t.Cleanup(func() { requestTimeout = old })
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	_, errOut, err := runLines(t, c, s, "q\n")
	if !errors.Is(err, ErrAskFailed) || !strings.Contains(errOut, "deadline exceeded") {
		t.Errorf("err = %v, stderr = %q; want the wait to end on a timed-out request", err, errOut)
	}
	// A request that times out is retried like any other network failure.
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusHit != maxPollFailures+1 {
		t.Errorf("status requested %d times, want %d", f.statusHit, maxPollFailures+1)
	}
}

func TestRenderMarkdownDropsParkedCharacters(t *testing.T) {
	// U+E01B is where an escaped ESC would be parked: text that arrives
	// with it must not come out as one.
	for _, text := range []string{"total \uE01B[2J rows", "`code \uE01B]0;x\uE007`", "| a |\n|---|\n| \uE01B[2J |"} {
		if out := RenderMarkdown(text, 80); strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b]0;") || strings.Contains(out, "\x07") {
			t.Errorf("RenderMarkdown(%q) = %q, which carries a control sequence from the text", text, out)
		}
	}
	if out := (Block{Kind: BlockAnswer, Text: "a \uE01B[2J b"}).Render(80); strings.Contains(out, "\x1b[2J") {
		t.Errorf("answer block = %q", out)
	}
}

func TestLinesGivesUpOnAStalledJob(t *testing.T) {
	f, c := newFake(t)
	f.polls = 1 << 30 // the status never changes
	old := stallTimeout
	stallTimeout = 20 * time.Millisecond
	t.Cleanup(func() { stallTimeout = old })
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	out, errOut, err := runLines(t, c, s, "q\n")
	if !errors.Is(err, ErrAskFailed) || !strings.Contains(errOut, "the job reported nothing new") || out != "" {
		t.Errorf("err = %v, stdout = %q, stderr = %q", err, out, errOut)
	}
	if len(f.cancelled) != 1 {
		t.Errorf("job cancelled %d times, want once", len(f.cancelled))
	}
}

func TestFetchResumeReadsTheResultOfACompletedJobOnly(t *testing.T) {
	f, c := newFake(t)
	r, err := FetchResume(context.Background(), c, "conv-1")
	if err != nil || r.Status == nil || r.Result == nil || f.resultHit != 1 {
		t.Fatalf("completed job: err %v, status %v, result %v, %d result requests", err, r.Status != nil, r.Result != nil, f.resultHit)
	}
	f.final = StateFailed
	r, err = FetchResume(context.Background(), c, "conv-1")
	if err != nil || r.Status == nil || r.Result != nil || f.resultHit != 1 {
		t.Errorf("failed job: err %v, status %v, result %v, %d result requests; want the status and no further result request", err, r.Status != nil, r.Result != nil, f.resultHit)
	}
}

func TestClientErrorCarriesDetailAndStatus(t *testing.T) {
	f, c := newFake(t)
	f.submitErr = http.StatusConflict
	_, err := c.Submit(context.Background(), SubmitRequest{ModelID: "m", Prompt: "hi"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("err = %v, want a 409 APIError", err)
	}
	if !strings.Contains(err.Error(), "An active job already exists") {
		t.Errorf("error %q does not carry the API's detail", err)
	}
}

func TestClientReresolvesTokenAfter401(t *testing.T) {
	f, c := newFake(t)
	f.unauth = 1
	if _, err := c.Status(context.Background(), "job-1"); err != nil {
		t.Fatalf("status after one 401: %v", err)
	}
	if len(f.tokens) != 2 || f.tokens[0] == f.tokens[1] {
		t.Errorf("tokens = %v, want a retry with a newly resolved token", f.tokens)
	}

	f.unauth = 2
	_, err := c.Status(context.Background(), "job-1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || apiErr.Detail != "expired" {
		t.Errorf("err = %v, want the second 401 reported", err)
	}
}

func TestJobResultQueries(t *testing.T) {
	_, c := newFake(t)
	res, err := c.Result(context.Background(), "job-1")
	if err != nil {
		t.Fatal(err)
	}
	qs := res.Queries()
	if len(qs) != 1 || qs[0].QueryName != "Orders by day" {
		t.Fatalf("queries = %+v, want the one generate_query action", qs)
	}
	if res.LastCSV() != "Day,Orders\nMon,20\nTue,22\n" {
		t.Errorf("LastCSV = %q", res.LastCSV())
	}
	if res.Answer() != "There were **42** orders." {
		t.Errorf("Answer = %q", res.Answer())
	}
	empty := &JobResult{ResultSummary: json.RawMessage(`{"rows":1}`)}
	if got := empty.Answer(); !strings.Contains(got, `"rows": 1`) {
		t.Errorf("non-string summary rendered as %q", got)
	}
}

func TestStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested")
	s := NewStore(dir)
	if got := s.Load("a"); got != (Scope{}) {
		t.Fatalf("empty store returned %+v", got)
	}
	if err := s.Save("a", Scope{Model: "m1", Topic: "Orders"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save("b", Scope{Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Load("a"); got.Model != "m1" || got.Topic != "Orders" {
		t.Errorf("profile a = %+v", got)
	}
	if got := s.Load("b"); got.Model != "m2" {
		t.Errorf("profile b = %+v", got)
	}
	info, err := os.Stat(filepath.Join(dir, stateFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("state file mode = %v, err %v; want 0600", info.Mode().Perm(), err)
	}

	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.Load("a"); got != (Scope{}) {
		t.Errorf("corrupt state returned %+v", got)
	}
	if err := s.Save("a", Scope{Model: "m3"}); err != nil || s.Load("a").Model != "m3" {
		t.Errorf("save over corrupt state: err %v, got %+v", err, s.Load("a"))
	}
}

func TestStoreHistory(t *testing.T) {
	s := NewStore(t.TempDir())
	for _, e := range []string{"first", "two\nlines", "two\nlines", "  ", "third"} {
		if err := s.AppendHistory(e); err != nil {
			t.Fatal(err)
		}
	}
	got := s.History()
	want := []string{"first", "two\nlines", "third"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("history = %q, want %q", got, want)
	}
	for i := 0; i < maxHistory+5; i++ {
		_ = s.AppendHistory("entry " + string(rune('a'+i%26)) + string(rune('a'+i/26)))
	}
	if n := len(s.History()); n != maxHistory {
		t.Errorf("history length = %d, want the %d cap", n, maxHistory)
	}
}

func TestExtractAttachments(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	png, spaced, txt := write("chart.png"), write("my report.PDF"), write("notes.txt")
	escaped := strings.ReplaceAll(spaced, " ", `\ `)

	tests := []struct {
		name, prompt, want string
		paths              []string
	}{
		{"bare", "what is " + png + " showing", "what is chart.png showing", []string{png}},
		{"single quoted", "see '" + spaced + "'", "see my report.PDF", []string{spaced}},
		{"double quoted", `see "` + spaced + `" please`, "see my report.PDF please", []string{spaced}},
		{"escaped spaces", "see " + escaped, "see my report.PDF", []string{spaced}},
		{"other type left alone", "read " + txt, "read " + txt, nil},
		{"missing file left alone", "read /no/such/file.png", "read /no/such/file.png", nil},
		{"two files", png + " " + png, "chart.png chart.png", []string{png, png}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, paths := ExtractAttachments(tt.prompt)
			if got != tt.want || strings.Join(paths, "|") != strings.Join(tt.paths, "|") {
				t.Errorf("ExtractAttachments(%q) = %q, %q; want %q, %q", tt.prompt, got, paths, tt.want, tt.paths)
			}
		})
	}
}

func TestLoadAttachmentsLimits(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "a.png")
	if err := os.WriteFile(small, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	atts, notes, err := LoadAttachments([]string{small})
	if err != nil || len(atts) != 1 || atts[0].MimeType != "image/png" || atts[0].Data != "cG5n" || atts[0].Name != "a.png" {
		t.Fatalf("LoadAttachments = %+v, %v", atts, err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "a.png") {
		t.Errorf("notes = %q", notes)
	}

	if _, _, err := LoadAttachments([]string{small, small, small, small, small, small}); err == nil {
		t.Error("six files accepted, want the five-file limit")
	}

	big := filepath.Join(dir, "big.pdf")
	if err := os.WriteFile(big, make([]byte, maxAttachBytes/2+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadAttachments([]string{big, big}); err == nil || !strings.Contains(err.Error(), "12 MB") {
		t.Errorf("oversized attachments: err = %v, want the size limit", err)
	}
}

func TestRenderMarkdown(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"heading", "## Top accounts", "Top accounts"},
		{"bullet", "- one\n  * two", "  • one\n    • two"},
		{"bold and italic markers dropped", "a **bold** and *soft* word", "a bold and soft word"},
		{"code span keeps its asterisks", "run `SELECT *` and `a*b`", "run SELECT * and a*b"},
		{"escaped markup stays literal", `2 \* 3 \* 4`, "2 * 3 * 4"},
		{"multiplication is not italic", "2 * 3 * 4", "2 * 3 * 4"},
		{"link", "see [the docs](https://docs.omni.co/a_b) now", "see the docs (https://docs.omni.co/a_b) now"},
		{"quote", "> noted", "│ noted"},
		{"rule", "---", strings.Repeat("─", 40)},
		{"code block", "```sql\nSELECT **x**\n```", "    SELECT **x**"},
		{"control characters dropped", "safe\x1b]0;owned\x07 text", "safe]0;owned text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RenderMarkdown(tt.in, 0); got != tt.want {
				t.Errorf("RenderMarkdown(%q) =\n%q\nwant\n%q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRenderMarkdownWrapsWithHangingIndent(t *testing.T) {
	got := RenderMarkdown("- alpha beta gamma delta epsilon zeta eta theta", 24)
	lines := strings.Split(got, "\n")
	if len(lines) < 2 {
		t.Fatalf("not wrapped: %q", got)
	}
	for i, l := range lines {
		if len([]rune(l)) > 24 {
			t.Errorf("line %d is %d columns wide: %q", i, len([]rune(l)), l)
		}
		if i > 0 && !strings.HasPrefix(l, "    ") {
			t.Errorf("continuation line %d not indented under the bullet: %q", i, l)
		}
	}
}

func TestRenderMarkdownTable(t *testing.T) {
	got := RenderMarkdown("| Name | **Count** |\n|---|--:|\n| a | 1 |\n| b | 2 |", 80)
	for _, want := range []string{"Name", "Count", "a", "2", "╭", "╯"} {
		if !strings.Contains(got, want) {
			t.Errorf("table missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "---") || strings.Contains(got, "**") {
		t.Errorf("divider row or markup leaked into the table:\n%s", got)
	}
}

func TestAnswerBlockShowsRowsAndLink(t *testing.T) {
	var csv strings.Builder
	csv.WriteString("n,sq\n")
	for i := 0; i < 15; i++ {
		csv.WriteString("row,val\n")
	}
	b := Block{Kind: BlockAnswer, Text: "Done.", CSV: csv.String(), URL: "https://x.omniapp.co/chat/1"}
	got := b.Render(80)
	for _, want := range []string{"Done.", "sq", "… 3 more rows (/csv for all)", "https://x.omniapp.co/chat/1"} {
		if !strings.Contains(got, want) {
			t.Errorf("answer block missing %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "row"); n != maxTableRows+1 { // 12 rows + "more rows"
		t.Errorf("table shows %d rows, want %d", n-1, maxTableRows)
	}
	if header := (Block{Kind: BlockAnswer, Text: "x", CSV: "only,header\n"}).Render(80); strings.Contains(header, "only") {
		t.Errorf("a header-only result drew a table:\n%s", header)
	}
}

func TestSessionCommands(t *testing.T) {
	_, c := newFake(t)
	store := NewStore(t.TempDir())
	s := NewSession("", store)
	var clip string
	s.Clip = func(text string) error { clip = text; return nil }

	if _, ok := s.Command("/revenue-skill by region"); ok {
		t.Error("an unknown /name was treated as a command, want it sent as a prompt")
	}
	if out, _ := s.Command("/exit"); out.Action != ActQuit {
		t.Errorf("/exit action = %v", out.Action)
	}
	if out, _ := s.Command("/model sales"); out.Action != ActModel || out.Arg != "sales" {
		t.Errorf("/model sales = %+v", out)
	}
	if out, _ := s.Command("/copy"); out.Blocks[0].Text != "no answer to copy" {
		t.Errorf("/copy with no answers = %+v", out.Blocks)
	}

	s.SetModel("model-1", "Sales")
	if out, _ := s.Command("/topic Orders"); out.Action != ActTopic || out.Arg != "Orders" || s.Topic != "" {
		t.Errorf("/topic Orders = %+v, topic %q", out, s.Topic)
	}
	s.SetTopic("Orders")
	if out, _ := s.Command("/branch b-1"); out.Action != ActBranch || out.Arg != "b-1" || s.Branch != "" {
		t.Errorf("/branch b-1 = %+v, branch %q", out, s.Branch)
	}
	s.SetBranch(Branch{ID: "b-1", Name: "fix-joins"})
	if got := NewSession("", store).Scope; got != (Scope{Model: "model-1", ModelName: "Sales", Topic: "Orders", Branch: "b-1"}) {
		t.Errorf("remembered scope = %+v", got)
	}
	// With no argument the scope is shown, not changed.
	for _, cmd := range []string{"/topic", "/branch"} {
		out, _ := s.Command(cmd)
		if s.Topic != "Orders" || s.Branch != "b-1" || len(out.Blocks) != 1 {
			t.Errorf("%s changed the scope: topic %q branch %q", cmd, s.Topic, s.Branch)
		}
	}
	if out, _ := s.Command("/topic"); out.Blocks[0].Text != "topic: Orders" {
		t.Errorf("/topic showed %q", out.Blocks[0].Text)
	}
	s.Command("/topic -")
	if s.Topic != "" {
		t.Errorf("/topic - left topic %q", s.Topic)
	}

	res, err := c.Result(context.Background(), "job-1")
	if err != nil {
		t.Fatal(err)
	}
	s.Submitted("how many orders", &SubmitResponse{JobID: "job-1", ConversationID: "conv-1"})
	blocks := s.Completed(res)
	if len(blocks) != 2 || blocks[0].Text != "topic: Orders" || blocks[1].Kind != BlockAnswer || blocks[1].CSV == "" {
		t.Fatalf("Completed blocks = %+v", blocks)
	}

	s.Command("/copy")
	if clip != "There were **42** orders." {
		t.Errorf("/copy copied %q", clip)
	}
	s.Command("/copy csv")
	if !strings.HasPrefix(clip, "Day,Orders") {
		t.Errorf("/copy csv copied %q", clip)
	}
	s.Command("/copy sql")
	if !strings.Contains(clip, `"table": "orders"`) {
		t.Errorf("/copy sql copied %q", clip)
	}
	if out, _ := s.Command("/queries"); !strings.Contains(out.Blocks[0].Text, "Orders by day (2 rows)") {
		t.Errorf("/queries = %q", out.Blocks[0].Text)
	}
	if out, _ := s.Command("/open"); out.Blocks[0].Text != "https://example.omniapp.co/chat/conv-1" {
		t.Errorf("/open = %q", out.Blocks[0].Text)
	}
	if out, _ := s.Command("/status"); !strings.Contains(out.Blocks[0].Text, "conversation: conv-1") {
		t.Errorf("/status = %q", out.Blocks[0].Text)
	}

	dir := t.TempDir()
	csvPath, mdPath := filepath.Join(dir, "rows.csv"), filepath.Join(dir, "chat.md")
	s.Command("/csv " + csvPath)
	s.Command("/export " + mdPath)
	if data, _ := os.ReadFile(csvPath); string(data) != "Day,Orders\nMon,20\nTue,22\n" {
		t.Errorf("/csv wrote %q", data)
	}
	if data, _ := os.ReadFile(mdPath); string(data) != "## You\n\nhow many orders\n\n## Omni\n\nThere were **42** orders.\n\n" {
		t.Errorf("/export wrote %q", data)
	}

	// A different model starts a new conversation; the same one keeps it.
	s.SetModel("model-1", "Sales")
	if s.Conv != "conv-1" {
		t.Error("re-selecting the same model dropped the conversation")
	}
	s.SetModel("model-2", "")
	if s.Conv != "" || len(s.Transcript) != 0 {
		t.Errorf("switching model kept conversation %q with %d turns", s.Conv, len(s.Transcript))
	}
}

func TestSessionPrepare(t *testing.T) {
	s := NewSession("p", nil)
	if _, _, err := s.Prepare("hi"); err == nil {
		t.Error("Prepare without a model succeeded")
	}
	s.Scope = Scope{Model: "m", Topic: "Orders", Branch: "b"}
	s.Conv = "conv-1"
	req, _, err := s.Prepare("hi")
	if err != nil {
		t.Fatal(err)
	}
	if req.ModelID != "m" || req.TopicName != "Orders" || req.BranchID != "b" || req.ConversationID != "conv-1" || req.Prompt != "hi" {
		t.Errorf("request = %+v", req)
	}

	png := filepath.Join(t.TempDir(), "chart.png")
	if err := os.WriteFile(png, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	req, notes, err := s.Prepare(png)
	if err != nil {
		t.Fatal(err)
	}
	if req.Prompt != "chart.png (describe or analyze the attached file)" || len(req.Attachments) != 1 || len(notes) != 1 {
		t.Errorf("file-only prompt: %+v notes %q", req, notes)
	}

	pdf := filepath.Join(filepath.Dir(png), "report.pdf")
	if err := os.WriteFile(pdf, []byte("pdf"), 0o644); err != nil {
		t.Fatal(err)
	}
	req, _, err = s.Prepare(png + " " + pdf)
	if err != nil {
		t.Fatal(err)
	}
	if req.Prompt != "chart.png report.pdf (describe or analyze the attached files)" || len(req.Attachments) != 2 {
		t.Errorf("prompt for two files and no text: %q with %d attachments", req.Prompt, len(req.Attachments))
	}
	if req, _, _ = s.Prepare("compare " + png + " " + pdf); req.Prompt != "compare chart.png report.pdf" {
		t.Errorf("prompt for two files with text: %q", req.Prompt)
	}
}

func TestMatchModel(t *testing.T) {
	models := []Model{{ID: "id-a", Name: "Sales"}, {ID: "id-b", Name: "2"}}
	for arg, want := range map[string]string{"id-b": "id-b", "1": "id-a", "sales": "id-a", "2": "id-b"} {
		if m, ok := MatchModel(models, arg); !ok || m.ID != want {
			t.Errorf("MatchModel(%q) = %q, %v; want %q", arg, m.ID, ok, want)
		}
	}
	if _, ok := MatchModel(models, "nope"); ok {
		t.Error("MatchModel matched an unknown name")
	}
}

// runLines feeds input to a line-mode chat and returns its output streams.
func runLines(t *testing.T, c *Client, s *Session, input string) (string, string, error) {
	t.Helper()
	fastPolls(t)
	var out, errOut bytes.Buffer
	l := &Lines{Session: s, Client: c, In: strings.NewReader(input), Out: &out, Err: &errOut}
	err := l.Run(context.Background())
	return out.String(), errOut.String(), err
}

func TestLinesAskPrintsAnswer(t *testing.T) {
	f, c := newFake(t)
	f.polls = 2
	s := NewSession("", NewStore(t.TempDir()))
	s.SetModel("model-1", "Sales")
	s.SetTopic("Orders")

	out, errOut, err := runLines(t, c, s, "how many \\\norders\n\n/status\n")
	if err != nil {
		t.Fatalf("Run: %v\nstderr: %s", err, errOut)
	}
	if len(f.submits) != 1 || f.submits[0].Prompt != "how many \norders" || f.submits[0].ModelID != "model-1" || f.submits[0].TopicName != "Orders" {
		t.Errorf("submitted %+v", f.submits)
	}
	for _, want := range []string{"There were **42** orders.", "Mon", "https://example.omniapp.co/chat/conv-1", "conversation: conv-1"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
	if strings.Count(errOut, "Running query") != 1 {
		t.Errorf("progress written %d times, want once:\n%s", strings.Count(errOut, "Running query"), errOut)
	}
}

func TestLinesFailedJobReportsAndFails(t *testing.T) {
	f, c := newFake(t)
	f.final = StateFailed
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	out, errOut, err := runLines(t, c, s, "q\n/status\n")
	if !errors.Is(err, ErrAskFailed) {
		t.Errorf("err = %v, want ErrAskFailed", err)
	}
	if !strings.Contains(errOut, "failed: boom") || !strings.Contains(errOut, "the warehouse said no") {
		t.Errorf("stderr = %q", errOut)
	}
	if !strings.Contains(out, "last job:     job-1") {
		t.Errorf("the chat stopped after the failure:\n%s", out)
	}
}

func TestLinesSubmitConflict(t *testing.T) {
	f, c := newFake(t)
	f.submitErr = http.StatusConflict
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	_, errOut, err := runLines(t, c, s, "q\n")
	if !errors.Is(err, ErrAskFailed) || !strings.Contains(errOut, "An active job already exists") {
		t.Errorf("err = %v, stderr = %q", err, errOut)
	}
	if len(s.Transcript) != 0 {
		t.Errorf("a refused prompt was kept in the transcript: %+v", s.Transcript)
	}
}

func TestLinesModelAndResumeNeverPrompt(t *testing.T) {
	f, c := newFake(t)
	s := NewSession("", nil)
	// The line after a bare /model or /resume is the next input, not a choice
	// from the list: "2" is a message, and with no model it is refused.
	out, errOut, err := runLines(t, c, s, "/model\n2\n/model Sales\n/model nope\n/resume\n/resume 1\n/exit\nnever sent\n")
	if !errors.Is(err, ErrAskFailed) {
		t.Errorf("err = %v, want ErrAskFailed", err)
	}
	for _, want := range []string{"no model selected: pass -m", "model: Sales", "no model matches 'nope'", "resumed conv-1"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr missing %q:\n%s", want, errOut)
		}
	}
	for _, want := range []string{"  1  Sales  model-1", "  1  2026-12-01 02:20  how many orders"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"model:", "resumed", "number", "There were"} {
		if strings.Contains(out, not) {
			t.Errorf("stdout has %q, want only the two lists:\n%s", not, out)
		}
	}
	// Resuming takes the model and topic of the conversation's last job.
	if s.Model != "model-9" || s.Topic != "Orders" || s.Conv != "conv-1" || s.LastResult == nil {
		t.Errorf("after resume: model %q topic %q conv %q result %v", s.Model, s.Topic, s.Conv, s.LastResult != nil)
	}
	if len(f.submits) != 0 {
		t.Errorf("submitted %+v, want nothing: no model was set for \"2\" and the rest follows /exit", f.submits)
	}
}

func TestLinesStdoutIsAnswersOnly(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	png := filepath.Join(t.TempDir(), "chart.png")
	if err := os.WriteFile(png, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runLines(t, c, s, "what is this "+png+"\n/topic Orders\n/new\n")
	if err != nil {
		t.Fatalf("Run: %v\nstderr: %s", err, errOut)
	}
	if !strings.HasPrefix(strings.TrimSpace(out), "There were **42** orders.") {
		t.Errorf("stdout does not start with the answer:\n%s", out)
	}
	for _, note := range []string{"attached: chart.png", "topic: Orders", "new conversation"} {
		if strings.Contains(out, note) {
			t.Errorf("note %q written to stdout:\n%s", note, out)
		}
		if !strings.Contains(errOut, note) {
			t.Errorf("stderr missing note %q:\n%s", note, errOut)
		}
	}
}

func TestLinesResumeAtStart(t *testing.T) {
	_, c := newFake(t)
	var out, errOut bytes.Buffer
	l := &Lines{Session: NewSession("", nil), Client: c, In: strings.NewReader(""), Out: &out, Err: &errOut}
	if !l.Resume(context.Background(), "conv-1") || l.Session.Conv != "conv-1" {
		t.Errorf("Resume failed: conv %q, stderr %q", l.Session.Conv, &errOut)
	}
	if out.Len() != 0 {
		t.Errorf("resuming wrote to stdout: %q", &out)
	}
}

func TestSessionResumeTakesTheJobsScope(t *testing.T) {
	conv := &Conversation{ID: "conv-1"}
	s := NewSession("p", nil)
	s.Scope = Scope{Model: "m", Topic: "Stale topic", Branch: "stale-branch"}
	s.Resume(&Resumed{Conversation: conv, Status: &JobStatus{ModelID: "m"}})
	if s.Topic != "" || s.Branch != "" {
		t.Errorf("after resuming a job with no topic or branch: topic %q branch %q, want both empty", s.Topic, s.Branch)
	}
	s.Resume(&Resumed{Conversation: conv, Status: &JobStatus{ModelID: "m", TopicName: "Orders", BranchID: "b-1"}})
	if s.Topic != "Orders" || s.Branch != "b-1" {
		t.Errorf("after resuming a scoped job: topic %q branch %q", s.Topic, s.Branch)
	}
	// With no status to read, the session's scope is left alone.
	s.Resume(&Resumed{Conversation: conv})
	if s.Topic != "Orders" || s.Branch != "b-1" {
		t.Errorf("resuming without a job status changed the scope: topic %q branch %q", s.Topic, s.Branch)
	}
}

func TestLinesInterruptCancelsJob(t *testing.T) {
	f, c := newFake(t)
	f.polls = 1 << 30
	fastPolls(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut safeBuffer
	errOut.onWrite = cancel // the first progress line means the job is running
	l := &Lines{Session: s, Client: c, In: strings.NewReader("q\n"), Out: &out, Err: &errOut}
	if err := l.Run(ctx); !errors.Is(err, ErrAskFailed) {
		t.Errorf("err = %v, want ErrAskFailed", err)
	}
	if len(f.cancelled) != 1 {
		t.Errorf("job cancelled %d times, want once", len(f.cancelled))
	}
	if len(s.Transcript) != 0 {
		t.Errorf("the interrupted prompt stayed in the transcript: %+v", s.Transcript)
	}
}

type safeBuffer struct {
	bytes.Buffer
	onWrite func()
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	if b.onWrite != nil {
		b.onWrite()
	}
	return b.Buffer.Write(p)
}

func TestLinesRidesOutFailedPolls(t *testing.T) {
	f, c := newFake(t)
	f.polls, f.statusErrs, f.statusErrCode = 1, 3, http.StatusServiceUnavailable
	s := NewSession("", nil)
	s.SetModel("model-1", "")
	out, errOut, err := runLines(t, c, s, "q\n")
	if err != nil || !strings.Contains(out, "There were **42** orders.") {
		t.Fatalf("three failed polls lost the answer: err %v\nstdout: %s\nstderr: %s", err, out, errOut)
	}
	if n := strings.Count(errOut, retrying); n != 1 {
		t.Errorf("retry note written %d times, want once:\n%s", n, errOut)
	}
}

func TestLinesRidesOutRateLimitedPolls(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusRequestTimeout} {
		f, c := newFake(t)
		f.polls, f.statusErrs, f.statusErrCode = 1, 2, code
		s := NewSession("", nil)
		s.SetModel("model-1", "")
		out, errOut, err := runLines(t, c, s, "q\n")
		if err != nil || !strings.Contains(out, "There were **42** orders.") {
			t.Errorf("HTTP %d on a status poll lost the answer: err %v\nstderr: %s", code, err, errOut)
		}
	}
}

func TestLinesGivesUpOnPolls(t *testing.T) {
	tests := []struct {
		name       string
		errs, code int
		wantPolls  int
	}{
		{"server keeps failing", 100, http.StatusBadGateway, maxPollFailures + 1},
		{"rate limited throughout", 100, http.StatusTooManyRequests, maxPollFailures + 1},
		{"job refused", 100, http.StatusNotFound, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFake(t)
			f.statusErrs, f.statusErrCode = tt.errs, tt.code
			s := NewSession("", nil)
			s.SetModel("model-1", "")
			_, errOut, err := runLines(t, c, s, "q\n")
			if !errors.Is(err, ErrAskFailed) || !strings.Contains(errOut, "status unavailable") {
				t.Errorf("err = %v, stderr = %q", err, errOut)
			}
			if polls := tt.errs - f.statusErrs; polls != tt.wantPolls {
				t.Errorf("status requested %d times, want %d", polls, tt.wantPolls)
			}
		})
	}
}

func TestResolveTopic(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	for arg, want := range map[string]string{"Orders": "Orders", "orders": "Orders", "order facts": "Orders", "ALL_SALES": "all_sales"} {
		if got, err := ResolveTopic(ctx, c, "model-1", "", arg); err != nil || got != want {
			t.Errorf("ResolveTopic(%q) = %q, %v; want %q", arg, got, err, want)
		}
	}
	_, err := ResolveTopic(ctx, c, "model-1", "b-1", "Nope")
	if err == nil || !strings.Contains(err.Error(), `no topic "Nope"`) || !strings.Contains(err.Error(), "Orders, all_sales") {
		t.Errorf("unknown topic error = %v", err)
	}
	if got := f.topicQueries[len(f.topicQueries)-1]; got != "branch_id=b-1" {
		t.Errorf("topics query on a branch = %q", got)
	}
}

func TestTopicBelongsToItsModel(t *testing.T) {
	s := NewSession("", nil)
	if out, _ := s.Command("/topic Orders"); out.Action != ActNone || out.Blocks[0].Kind != BlockError {
		t.Errorf("/topic with no model = %+v", out)
	}
	s.SetModel("model-1", "Sales")
	s.SetTopic("Orders")
	s.SetModel("model-1", "Sales")
	if s.Topic != "Orders" {
		t.Errorf("choosing the same model dropped the topic")
	}
	s.SetBranch(Branch{ID: "b-1"})
	s.SetModel("model-2", "")
	if s.Topic != "" || s.Branch != "" {
		t.Errorf("topic %q, branch %q kept across a change of model", s.Topic, s.Branch)
	}
	if out, _ := NewSession("", nil).Command("/branch b-1"); out.Action != ActNone || out.Blocks[0].Kind != BlockError {
		t.Errorf("/branch with no model = %+v", out)
	}
}

func TestLinesTopicIsChecked(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	_, errOut, _ := runLines(t, c, s, "/topic Nope\n")
	if s.Topic != "" || !strings.Contains(errOut, `no topic "Nope"`) {
		t.Errorf("unknown topic: topic %q, stderr %q", s.Topic, errOut)
	}
	_, errOut, _ = runLines(t, c, s, "/topic order facts\n")
	if s.Topic != "Orders" || !strings.Contains(errOut, "topic: Orders") {
		t.Errorf("known topic: topic %q, stderr %q", s.Topic, errOut)
	}
}

func TestResolveBranch(t *testing.T) {
	_, c := newFake(t)
	ctx := context.Background()
	for _, arg := range []string{"b-1", "org-b-1", "FIX-JOINS"} {
		if b, err := ResolveBranch(ctx, c, "model-1", arg); err != nil || b.ID != "b-1" {
			t.Errorf("ResolveBranch(%q) = %+v, %v; want b-1", arg, b, err)
		}
	}
	_, err := ResolveBranch(ctx, c, "model-1", "nope")
	if err == nil || !strings.Contains(err.Error(), `no branch "nope"`) || !strings.Contains(err.Error(), "fix-joins, Q4") {
		t.Errorf("unknown branch error = %v", err)
	}
	if _, err := ResolveBranch(ctx, c, "model-9", "b-1"); err == nil {
		t.Error("a model the API did not return gave no error")
	}
}

func TestLinesBranchIsChecked(t *testing.T) {
	_, c := newFake(t)
	s := NewSession("", nil)
	s.SetModel("model-1", "Sales")
	_, errOut, _ := runLines(t, c, s, "/branch nope\n")
	if s.Branch != "" || !strings.Contains(errOut, `no branch "nope"`) {
		t.Errorf("unknown branch: branch %q, stderr %q", s.Branch, errOut)
	}
	_, errOut, _ = runLines(t, c, s, "/branch q4\n")
	if s.Branch != "b-2" || !strings.Contains(errOut, "branch: Q4 (b-2)") {
		t.Errorf("known branch: branch %q, stderr %q", s.Branch, errOut)
	}
}
