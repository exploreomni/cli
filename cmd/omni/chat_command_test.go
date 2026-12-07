package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// chatServer fakes the endpoints one question needs: submit, a status that
// is already complete, and the result.
func chatServer(t *testing.T, state string, gotModel *string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/ai/jobs":
			var body struct {
				ModelID string `json:"modelId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			*gotModel = body.ModelID
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"jobId": "j1", "conversationId": "c1"})
		case r.Method == "GET" && r.URL.Path == "/api/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{
				map[string]any{"id": "model-7", "name": "Sales"},
			}})
		case r.Method == "GET" && r.URL.Path == "/api/v1/ai/conversations/c1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "messages": []any{}})
		case r.Method == "GET" && r.URL.Path == "/api/v1/ai/jobs/j1":
			_ = json.NewEncoder(w).Encode(map[string]any{"state": state, "error": map[string]any{"message": "boom"}})
		case r.Method == "GET" && r.URL.Path == "/api/v1/ai/jobs/j1/result":
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Forty-two."})
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func newChatRoot(stdin string) (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	root := &cobra.Command{Use: "omni"}
	addGlobalFlags(root)
	addChatCommand(root)
	var out, errOut bytes.Buffer
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(&out)
	root.SetErr(&errOut)
	return root, &out, &errOut
}

func TestChatCmd_PipedQuestionPrintsAnswer(t *testing.T) {
	var gotModel string
	ts := chatServer(t, "COMPLETE", &gotModel)
	setEmailLookupEnv(t, ts.URL)
	t.Setenv("OMNI_CONFIG_DIR", t.TempDir())

	root, out, errOut := newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "model-7"})
	if err := root.Execute(); err != nil {
		t.Fatalf("chat: %v\nstderr: %s", err, errOut)
	}
	if gotModel != "model-7" {
		t.Errorf("submitted modelId %q, want model-7", gotModel)
	}
	if !strings.Contains(out.String(), "Forty-two.") {
		t.Errorf("stdout = %q, want the answer", out)
	}

	// The model is remembered for the profile, so a later run needs no -m.
	gotModel = ""
	root, _, errOut = newChatRoot("again?\n")
	root.SetArgs([]string{"chat"})
	if err := root.Execute(); err != nil {
		t.Fatalf("second chat: %v\nstderr: %s", err, errOut)
	}
	if gotModel != "model-7" {
		t.Errorf("second run submitted modelId %q, want the remembered model-7", gotModel)
	}
}

func TestChatCmd_PipedWithoutModelOrConversationFails(t *testing.T) {
	var gotModel string
	ts := chatServer(t, "COMPLETE", &gotModel)
	setEmailLookupEnv(t, ts.URL)
	t.Setenv("OMNI_CONFIG_DIR", t.TempDir())

	// No model remembered and none given: the question is refused, and the
	// next line is not read as a choice of model.
	root, out, errOut := newChatRoot("how many?\n1\n")
	root.SetArgs([]string{"chat"})
	if err := root.Execute(); err == nil {
		t.Fatal("chat with no model returned no error")
	}
	if !strings.Contains(errOut.String(), "pass -m") || out.Len() != 0 || gotModel != "" {
		t.Errorf("stderr = %q, stdout = %q, submitted to %q; want a pointer to -m and nothing else", errOut, out, gotModel)
	}

	// --resume with no ID picks from a list, which needs a terminal.
	root, out, _ = newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "model-7", "--resume"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "--resume <conversation-id>") || out.Len() != 0 || gotModel != "" {
		t.Errorf("chat --resume on a pipe = %v, stdout %q, submitted to %q", err, out, gotModel)
	}

	// A conversation that cannot be resumed stops the run: its questions
	// are not sent into a new conversation.
	root, _, _ = newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "model-7", "--resume=conv-missing"})
	if err := root.Execute(); err == nil || gotModel != "" {
		t.Errorf("chat --resume=<unknown> = %v, submitted to %q", err, gotModel)
	}
}

func TestChatCmd_ResumeTakesItsIDEitherWay(t *testing.T) {
	var gotModel string
	ts := chatServer(t, "COMPLETE", &gotModel)
	setEmailLookupEnv(t, ts.URL)
	t.Setenv("OMNI_CONFIG_DIR", t.TempDir())

	for _, args := range [][]string{
		{"chat", "-m", "model-7", "--resume", "c1"},
		{"chat", "-m", "model-7", "--resume=c1"},
		{"chat", "--resume", "c1", "-m", "model-7"},
	} {
		root, out, errOut := newChatRoot("how many?\n")
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Errorf("%v: %v\nstderr: %s", args, err, errOut)
		}
		if !strings.Contains(errOut.String(), "resumed c1") || !strings.Contains(out.String(), "Forty-two.") {
			t.Errorf("%v: stderr %q, stdout %q; want the conversation resumed and the answer", args, errOut, out)
		}
	}

	// An argument is only ever --resume's ID.
	gotModel = ""
	root, _, _ := newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "model-7", "stray"})
	if err := root.Execute(); err == nil || gotModel != "" {
		t.Errorf("chat with a stray argument = %v, submitted to %q; want it refused", err, gotModel)
	}
}

func TestChatCmd_FailedJobExitsNonZero(t *testing.T) {
	var gotModel string
	ts := chatServer(t, "FAILED", &gotModel)
	setEmailLookupEnv(t, ts.URL)
	t.Setenv("OMNI_CONFIG_DIR", t.TempDir())

	root, out, errOut := newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "model-7"})
	if err := root.Execute(); err == nil {
		t.Fatal("chat with a failed job returned no error")
	}
	if got := errOut.String(); !strings.Contains(got, "failed: boom") || strings.Contains(got, "Error:") {
		t.Errorf("stderr = %q, want the failure once and no cobra Error line", got)
	}
	if strings.Contains(out.String(), "boom") {
		t.Errorf("failure written to stdout: %q", out)
	}
}

func TestChatCmd_ModelByNameAndUnknownModel(t *testing.T) {
	var gotModel string
	ts := chatServer(t, "COMPLETE", &gotModel)
	setEmailLookupEnv(t, ts.URL)
	t.Setenv("OMNI_CONFIG_DIR", t.TempDir())

	root, _, errOut := newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "sales"})
	if err := root.Execute(); err != nil {
		t.Fatalf("chat -m <name>: %v\nstderr: %s", err, errOut)
	}
	if gotModel != "model-7" {
		t.Errorf("-m sales submitted modelId %q, want model-7", gotModel)
	}

	// A profile name given to -m is not a model: refuse it before asking
	// anything, and don't remember it.
	gotModel = ""
	root, _, _ = newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", "Acme Internal"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), `no explorable model with the ID or name "Acme Internal"`) || !strings.Contains(err.Error(), "--profile") {
		t.Fatalf("chat -m <not a model> = %v, want an error pointing at --profile", err)
	}
	if gotModel != "" {
		t.Errorf("a question was submitted to %q", gotModel)
	}
	// An ID is checked the same way: one from another profile is refused.
	const otherID = "0b7f0a52-5d0f-4c5e-9a53-0d2f6f1f8a11"
	root, _, _ = newChatRoot("how many?\n")
	root.SetArgs([]string{"chat", "-m", otherID})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), otherID) || gotModel != "" {
		t.Fatalf("chat -m <unknown ID> = %v, submitted to %q; want it refused", err, gotModel)
	}
	gotModel = ""
	root, _, _ = newChatRoot("again?\n")
	root.SetArgs([]string{"chat"})
	_ = root.Execute()
	if gotModel != "model-7" {
		t.Errorf("after the refused -m, the remembered model is %q, want model-7", gotModel)
	}
}

// TestChatEndpointsExistInSpec pins the paths internal/chat calls to the
// embedded spec: they are written by hand there, so a spec sync that renames
// or drops one has to fail here.
func TestChatEndpointsExistInSpec(t *testing.T) {
	data, err := specFS.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	for _, op := range []struct{ method, path string }{
		{"post", "/api/v1/ai/jobs"},
		{"get", "/api/v1/ai/jobs/{jobId}"},
		{"get", "/api/v1/ai/jobs/{jobId}/result"},
		{"post", "/api/v1/ai/jobs/{jobId}/cancel"},
		{"get", "/api/v1/ai/conversations"},
		{"get", "/api/v1/ai/conversations/{conversationId}"},
		{"get", "/api/v1/models"},
		{"get", "/api/v1/models/{modelId}/topic"},
	} {
		if _, ok := spec.Paths[op.path][op.method]; !ok {
			t.Errorf("%s %s is not in the spec", strings.ToUpper(op.method), op.path)
		}
	}
}
