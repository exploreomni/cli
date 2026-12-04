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
