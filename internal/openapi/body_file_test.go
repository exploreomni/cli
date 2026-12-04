package openapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestBuildCommand_BodyFileAlone(t *testing.T) {
	// Include quotes, backslashes, JS regexes, and HTML tags that routinely trip
	// manual JSON escaping (e.g. \s inside JS regexes and <script> tags).
	rawHTML := "<!doctype html>\n<script>const re = /^[\\s]*[=+@-]/; const s = \"a & b < c\";</script>\n"
	path := writeTempBody(t, "app.html", rawHTML)

	var captured APIRequest
	cmd := bodyCmd(t, func(req APIRequest) error { captured = req; return nil })
	cmd.SetArgs([]string{"--body-file", "html=" + path})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var decoded map[string]string
	if err := json.Unmarshal(captured.Body, &decoded); err != nil {
		t.Fatalf("body is not valid JSON (%s): %v", string(captured.Body), err)
	}
	if decoded["html"] != rawHTML {
		t.Errorf("html = %q, want %q", decoded["html"], rawHTML)
	}
	// HTML angle brackets must not be bloated into \u003c / \u003e.
	if strings.Contains(string(captured.Body), `\u003c`) {
		t.Errorf("body escaped '<' as \\u003c: %s", string(captured.Body))
	}
}

func TestBuildCommand_BodyFileMergesWithBodyAndNestedPath(t *testing.T) {
	htmlPath := writeTempBody(t, "app.html", "<h1>Hello</h1>")
	sqlPath := writeTempBody(t, "query.sql", "SELECT 1\nFROM orders")

	var captured APIRequest
	cmd := bodyCmd(t, func(req APIRequest) error { captured = req; return nil })
	cmd.SetArgs([]string{
		"--body", `{"settings":{"allowDownloads":true},"count":9007199254740993}`,
		"--body-file", "app.html=" + htmlPath,
		"--body-file", "query.sql=" + sqlPath,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var decoded map[string]any
	dec := json.NewDecoder(strings.NewReader(string(captured.Body)))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	settings := decoded["settings"].(map[string]any)
	if settings["allowDownloads"] != true {
		t.Errorf("settings.allowDownloads = %v, want true", settings["allowDownloads"])
	}
	// Large integer preserved via UseNumber().
	if got := decoded["count"].(json.Number).String(); got != "9007199254740993" {
		t.Errorf("count = %s, want 9007199254740993", got)
	}
	if got := decoded["app"].(map[string]any)["html"]; got != "<h1>Hello</h1>" {
		t.Errorf("app.html = %v, want <h1>Hello</h1>", got)
	}
	if got := decoded["query"].(map[string]any)["sql"]; got != "SELECT 1\nFROM orders" {
		t.Errorf("query.sql = %v, want SELECT 1\\nFROM orders", got)
	}
}

func TestBuildCommand_BodyFileStdin(t *testing.T) {
	var captured APIRequest
	cmd := bodyCmd(t, func(req APIRequest) error { captured = req; return nil })
	cmd.SetArgs([]string{"--body", `{"name":"demo"}`, "--body-file", "html=-"})

	withStdin(t, "<p>from stdin</p>", func() {
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute: %v", err)
		}
	})

	var decoded map[string]string
	if err := json.Unmarshal(captured.Body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded["name"] != "demo" || decoded["html"] != "<p>from stdin</p>" {
		t.Errorf("decoded = %#v", decoded)
	}
}

func TestBuildCommand_BodyFileStdinConflictRejected(t *testing.T) {
	called := false
	cmd := bodyCmd(t, func(req APIRequest) error { called = true; return nil })
	cmd.SetArgs([]string{"--body", "-", "--body-file", "html=-"})

	withStdin(t, `{"a":1}`, func() {
		err := cmd.Execute()
		if err == nil {
			t.Fatal("expected error when both --body and --body-file read stdin")
		}
		if !strings.Contains(err.Error(), "only be read once") {
			t.Errorf("error = %q, want stdin reuse error", err.Error())
		}
	})
	if called {
		t.Error("executor ran despite stdin conflict")
	}
}

func TestBuildCommand_BodyFileAtPrefixHint(t *testing.T) {
	path := writeTempBody(t, "app.html", "<p>hi</p>")

	cmd := bodyCmd(t, func(req APIRequest) error { return nil })
	cmd.SetArgs([]string{"--body-file", "html=@" + path})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when caller prefixed path with @")
	}
	if !strings.Contains(err.Error(), `drop the leading "@"`) {
		t.Errorf("error = %q, want @ hint", err.Error())
	}
}

func TestBuildCommand_BodyFileEmptyFileAllowed(t *testing.T) {
	path := writeTempBody(t, "empty.md", "")

	var captured APIRequest
	cmd := bodyCmd(t, func(req APIRequest) error { captured = req; return nil })
	cmd.SetArgs([]string{"--body-file", "content=" + path})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if string(captured.Body) != `{"content":""}` {
		t.Errorf("body = %q, want %q", string(captured.Body), `{"content":""}`)
	}
}

func TestBuildCommand_BodyFileValidationErrors(t *testing.T) {
	validFile := writeTempBody(t, "a.txt", "hello")
	missingFile := filepath.Join(t.TempDir(), "missing.txt")

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "missing equals",
			args:    []string{"--body-file", "html"},
			wantErr: "expects field=path",
		},
		{
			name:    "empty path segment",
			args:    []string{"--body-file", "app..html=" + validFile},
			wantErr: "empty path segment",
		},
		{
			name:    "missing file",
			args:    []string{"--body-file", "html=" + missingFile},
			wantErr: "body file not found",
		},
		{
			name:    "non-object body",
			args:    []string{"--body", `[1,2,3]`, "--body-file", "html=" + validFile},
			wantErr: "requires a JSON object",
		},
		{
			name:    "intermediate non-object",
			args:    []string{"--body", `{"app":"not-an-object"}`, "--body-file", "app.html=" + validFile},
			wantErr: "not a JSON object",
		},
		{
			name:    "duplicate stdin",
			args:    []string{"--body-file", "a=-", "--body-file", "b=-"},
			wantErr: "only be read once",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			cmd := bodyCmd(t, func(req APIRequest) error { called = true; return nil })
			cmd.SetArgs(tc.args)
			withStdin(t, "stdin-data", func() {
				err := cmd.Execute()
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErr)
				}
			})
			if called {
				t.Error("executor should not be called on validation error")
			}
		})
	}
}

func newSpecRoot(t *testing.T, specBytes []byte, exec Executor) *cobra.Command {
	t.Helper()
	cmds, err := GenerateCommands(specBytes, exec)
	if err != nil {
		t.Fatalf("GenerateCommands: %v", err)
	}
	root := &cobra.Command{Use: "omni", SilenceUsage: true, SilenceErrors: true}
	for _, c := range cmds {
		root.AddCommand(c)
	}
	return root
}

func TestSpecCommands_BodyFileRegistrationAndSchemaCheck(t *testing.T) {
	specBytes, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.json"))
	if err != nil {
		t.Fatalf("reading api/openapi.json: %v", err)
	}

	var captured APIRequest
	root := newSpecRoot(t, specBytes, func(req APIRequest) error {
		captured = req
		return nil
	})

	// JSON body endpoint has --body-file; GET and multipart endpoints do not.
	putApp, _, err := root.Find([]string{"documents", "put-app-auto-draft"})
	if err != nil {
		t.Fatalf("find put-app-auto-draft: %v", err)
	}
	if putApp.Flags().Lookup(bodyFileFlagName) == nil {
		t.Fatal("expected --body-file on documents put-app-auto-draft")
	}

	modelsList, _, err := root.Find([]string{"models", "list"})
	if err != nil {
		t.Fatalf("find models list: %v", err)
	}
	if modelsList.Flags().Lookup(bodyFileFlagName) != nil {
		t.Error("GET command models list should not expose --body-file")
	}

	uploadsCreate, _, err := root.Find([]string{"uploads", "create"})
	if err != nil {
		t.Fatalf("find uploads create: %v", err)
	}
	if uploadsCreate.Flags().Lookup(bodyFileFlagName) != nil {
		t.Error("multipart command uploads create should not expose --body-file")
	}

	// Unknown top-level field on a closed schema fails client-side before executing.
	htmlPath := writeTempBody(t, "app.html", "<div>ok</div>")
	root.SetArgs([]string{"documents", "put-app-auto-draft", "doc123", "--body-file", "htmll=" + htmlPath})
	if err := root.Execute(); err == nil {
		t.Fatal("expected unknown top-level field error on put-app-auto-draft")
	} else if !strings.Contains(err.Error(), `unknown body field "htmll"`) {
		t.Errorf("error = %q, want unknown body field diagnostic", err.Error())
	}

	// Shorthand command (documents v2-create) merges shorthand args with --body-file.
	root2 := newSpecRoot(t, specBytes, func(req APIRequest) error {
		captured = req
		return nil
	})
	root2.SetArgs([]string{
		"documents", "v2-create",
		"770e8400-e29b-41d4-a716-446655440002", "My App",
		"--body-file", "app.html=" + htmlPath,
	})
	if err := root2.Execute(); err != nil {
		t.Fatalf("v2-create shorthand + --body-file: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(captured.Body, &body); err != nil {
		t.Fatalf("unmarshal v2-create body: %v", err)
	}
	if body["name"] != "My App" || body["app"].(map[string]any)["html"] != "<div>ok</div>" {
		t.Errorf("unexpected v2-create body: %s", string(captured.Body))
	}

	// Shorthand command called with --body-file alone (no positional shorthand args).
	qPath := writeTempBody(t, "q.txt", "How do I use window.omni?")
	root3 := newSpecRoot(t, specBytes, func(req APIRequest) error {
		captured = req
		return nil
	})
	root3.SetArgs([]string{"ai", "search-omni-docs", "--body-file", "question=" + qPath})
	if err := root3.Execute(); err != nil {
		t.Fatalf("ai search-omni-docs --body-file alone: %v", err)
	}
	if string(captured.Body) != `{"question":"How do I use window.omni?"}` {
		t.Errorf("body = %q", string(captured.Body))
	}
}
