package openapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pb33f/libopenapi"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------------------
// assembleBody unit tests
//
// assembleBody converts positional CLI args and promoted flags into a JSON
// request body. These tests verify that each transform type ("string",
// "email-list", etc.) produces the correct JSON structure, that path params
// are excluded from the body, that promoted flags merge in correctly, and
// that bool flags are serialized as JSON booleans rather than strings.
// ---------------------------------------------------------------------------

func newMockCmd(flags map[string]string) *cobra.Command {
	cmd := &cobra.Command{Use: "test"}
	for k, v := range flags {
		cmd.Flags().String(k, v, "")
	}
	return cmd
}

func operationFromRealSpec(t *testing.T, operationID string) *operationInfo {
	t.Helper()
	ops := operationsFromRealSpec(t)
	if op, ok := ops[operationID]; ok {
		return op
	}
	t.Fatalf("operation %q not found in spec", operationID)
	return nil
}

func operationsFromRealSpec(t *testing.T) map[string]*operationInfo {
	t.Helper()
	doc, err := libopenapi.NewDocument(loadSpec(t))
	if err != nil {
		t.Fatalf("parsing spec: %v", err)
	}
	model, err := doc.BuildV3Model()
	if err != nil {
		t.Fatalf("building spec model: %v", err)
	}

	groups := map[string][]*operationInfo{}
	for pair := model.Model.Paths.PathItems.First(); pair != nil; pair = pair.Next() {
		extractOperations(pair.Key(), pair.Value(), groups)
	}
	opsByID := map[string]*operationInfo{}
	for _, ops := range groups {
		for _, op := range ops {
			opsByID[op.OperationID] = op
		}
	}
	return opsByID
}

func TestAssembleBody_StringTransform(t *testing.T) {
	sh := &BodyShorthand{
		Args: []ArgMapping{
			{FieldPath: "question", Transform: "string"},
		},
	}
	cmd := newMockCmd(nil)
	body, err := assembleBody(sh, []string{"How do I add a format?"}, 0, cmd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	json.Unmarshal(body, &parsed)
	if parsed["question"] != "How do I add a format?" {
		t.Errorf("question = %v, want 'How do I add a format?'", parsed["question"])
	}
}

func TestAssembleBody_EmailListTransform(t *testing.T) {
	sh := &BodyShorthand{
		Args: []ArgMapping{
			{FieldPath: "users", Transform: "email-list"},
		},
	}
	cmd := newMockCmd(nil)
	body, err := assembleBody(sh, []string{"a@co.com,b@co.com,c@co.com"}, 0, cmd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	json.Unmarshal(body, &parsed)
	users, ok := parsed["users"].([]interface{})
	if !ok {
		t.Fatalf("users is not an array: %T", parsed["users"])
	}
	if len(users) != 3 {
		t.Fatalf("expected 3 users, got %d", len(users))
	}

	emails := []string{"a@co.com", "b@co.com", "c@co.com"}
	for i, u := range users {
		um := u.(map[string]interface{})
		if um["email"] != emails[i] {
			t.Errorf("users[%d].email = %v, want %s", i, um["email"], emails[i])
		}
	}
}

func TestAssembleBody_EmailListTrimsWhitespace(t *testing.T) {
	sh := &BodyShorthand{
		Args: []ArgMapping{
			{FieldPath: "users", Transform: "email-list"},
		},
	}
	cmd := newMockCmd(nil)
	body, err := assembleBody(sh, []string{"a@co.com, b@co.com , c@co.com"}, 0, cmd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	json.Unmarshal(body, &parsed)
	users := parsed["users"].([]interface{})
	emails := []string{"a@co.com", "b@co.com", "c@co.com"}
	for i, u := range users {
		um := u.(map[string]interface{})
		if um["email"] != emails[i] {
			t.Errorf("users[%d].email = %v, want %s", i, um["email"], emails[i])
		}
	}
}

func TestAssembleBody_WithPathParams(t *testing.T) {
	sh := &BodyShorthand{
		Args: []ArgMapping{
			{FieldPath: "userId", Transform: "string"},
		},
	}
	cmd := newMockCmd(nil)
	// args[0] is a path param, args[1] is the shorthand arg
	body, err := assembleBody(sh, []string{"doc-123", "user-456"}, 1, cmd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	json.Unmarshal(body, &parsed)
	if parsed["userId"] != "user-456" {
		t.Errorf("userId = %v, want user-456", parsed["userId"])
	}
	if _, exists := parsed["doc-123"]; exists {
		t.Error("path param should not appear in body")
	}
}

func TestAssembleBody_WithPromotedFlags(t *testing.T) {
	sh := &BodyShorthand{
		Args: []ArgMapping{
			{FieldPath: "name", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "color", FieldPath: "color"},
			{FlagName: "description", FieldPath: "description"},
		},
	}
	cmd := newMockCmd(map[string]string{"color": "#ff0000", "description": ""})
	body, err := assembleBody(sh, []string{"my-label"}, 0, cmd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	json.Unmarshal(body, &parsed)
	if parsed["name"] != "my-label" {
		t.Errorf("name = %v, want my-label", parsed["name"])
	}
	if parsed["color"] != "#ff0000" {
		t.Errorf("color = %v, want #ff0000", parsed["color"])
	}
	if _, exists := parsed["description"]; exists {
		t.Error("empty flag should not appear in body")
	}
}

func TestAssembleBody_BoolFlag(t *testing.T) {
	sh := &BodyShorthand{
		Flags: []FlagMapping{
			{FlagName: "run-query", FieldPath: "runQuery"},
		},
	}
	cmd := newMockCmd(map[string]string{"run-query": "true"})
	op := operationFromRealSpec(t, "aiGenerateQuery")
	body, err := assembleBody(sh, nil, 0, cmd, op.BodySchema)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	json.Unmarshal(body, &parsed)
	if parsed["runQuery"] != true {
		t.Errorf("runQuery = %v, want true", parsed["runQuery"])
	}
}

func TestAssembleBody_InvalidBoolFlag(t *testing.T) {
	sh := &BodyShorthand{
		Flags: []FlagMapping{
			{FlagName: "workbook-url", FieldPath: "workbookUrl"},
		},
	}
	cmd := newMockCmd(map[string]string{"workbook-url": "not-a-bool"})
	op := operationFromRealSpec(t, "aiGenerateQuery")
	_, err := assembleBody(sh, nil, 0, cmd, op.BodySchema)
	if err == nil {
		t.Fatal("expected invalid boolean error")
	}
	if !strings.Contains(err.Error(), `invalid --workbook-url value "not-a-bool": expected a boolean`) {
		t.Fatalf("error = %q, want invalid --workbook-url boolean error", err)
	}
}

func TestShorthand_BooleanFlagTypesComeFromSpec(t *testing.T) {
	tests := []struct {
		operationID string
		fieldPath   string
	}{
		{operationID: "aiGenerateQuery", fieldPath: "runQuery"},
		{operationID: "aiGenerateQuery", fieldPath: "workbookUrl"},
		{operationID: "aiJobSubmit", fieldPath: "progressWebhookEnabled"},
	}

	for _, tt := range tests {
		t.Run(tt.operationID+"/"+tt.fieldPath, func(t *testing.T) {
			op := operationFromRealSpec(t, tt.operationID)
			got, err := shorthandFieldType(op.BodySchema, tt.fieldPath)
			if err != nil {
				t.Fatalf("resolving field type: %v", err)
			}
			if got != "boolean" {
				t.Fatalf("field type = %q, want boolean", got)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// flexibleArgs validator tests
//
// flexibleArgs returns a cobra arg validator that accepts different arg
// counts depending on context: when --body/--json-body is provided, only
// path params are expected; in shorthand mode, path params + shorthand args
// are required; for flags-only shorthands, only path params are expected.
// These tests verify each mode rejects wrong arg counts.
// ---------------------------------------------------------------------------

func TestFlexibleArgs_ShorthandMode(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("body", "", "")
	cmd.Flags().String("json-body", "", "")
	validator := flexibleArgs(1, 1)

	// 2 args (1 path + 1 shorthand) should pass
	if err := validator(cmd, []string{"path-param", "shorthand-arg"}); err != nil {
		t.Errorf("expected pass with 2 args: %v", err)
	}

	// 1 arg should fail (missing shorthand)
	if err := validator(cmd, []string{"path-param"}); err == nil {
		t.Error("expected error with 1 arg in shorthand mode")
	}
}

// mustSetFlag marks a flag as explicitly provided, the way parsing a command
// line does — body mode is selected by Changed, not by the value.
func mustSetFlag(t *testing.T, cmd *cobra.Command, name, value string) {
	t.Helper()
	if err := cmd.Flags().Set(name, value); err != nil {
		t.Fatalf("set --%s: %v", name, err)
	}
}

func TestFlexibleArgs_BodyMode(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("body", "", "")
	cmd.Flags().String("json-body", "", "")
	mustSetFlag(t, cmd, "body", `{"key":"val"}`)
	validator := flexibleArgs(1, 1)

	// 1 arg (path param only) should pass when --body is set
	if err := validator(cmd, []string{"path-param"}); err != nil {
		t.Errorf("expected pass with 1 arg + --body: %v", err)
	}

	// 2 args should fail when --body is set
	if err := validator(cmd, []string{"path-param", "extra"}); err == nil {
		t.Error("expected error with 2 args + --body")
	}
}

func TestFlexibleArgs_JsonBodyMode(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("body", "", "")
	cmd.Flags().String("json-body", "", "")
	mustSetFlag(t, cmd, "json-body", `{"key":"val"}`)
	validator := flexibleArgs(1, 1)

	if err := validator(cmd, []string{"path-param"}); err != nil {
		t.Errorf("expected pass with 1 arg + --json-body: %v", err)
	}
}

func TestFlexibleArgs_FlagsOnly(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("body", "", "")
	cmd.Flags().String("json-body", "", "")
	validator := flexibleArgs(1, 0)

	// 1 arg (path param) should pass
	if err := validator(cmd, []string{"path-param"}); err != nil {
		t.Errorf("expected pass with 1 arg: %v", err)
	}

	// 0 args should fail
	if err := validator(cmd, []string{}); err == nil {
		t.Error("expected error with 0 args")
	}
}

// ---------------------------------------------------------------------------
// Integration tests: buildCommand + shorthand
//
// These tests wire up the full pipeline: buildCommand creates a cobra
// command from an operationInfo, applyBodyShorthand attaches the shorthand,
// and then we execute the command with real CLI args. A mock executor
// captures the resulting APIRequest so we can verify the path, body JSON,
// and flag values match what we'd expect from the shorthand expansion.
// ---------------------------------------------------------------------------

func TestShorthand_AiSearchOmniDocs(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiSearchOmniDocs",
		Method:      "POST",
		Path:        "/api/v1/ai/search-omni-docs",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"How do I add a format to a dimension?"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(captured.Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["question"] != "How do I add a format to a dimension?" {
		t.Errorf("question = %v, want 'How do I add a format to a dimension?'", body["question"])
	}
}

func TestShorthand_AiGenerateQuery(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiGenerateQuery",
		Method:      "POST",
		Path:        "/api/v1/ai/generate-query",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"model-uuid-123", "Show total revenue by month"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(captured.Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["modelId"] != "model-uuid-123" {
		t.Errorf("modelId = %v, want model-uuid-123", body["modelId"])
	}
	if body["prompt"] != "Show total revenue by month" {
		t.Errorf("prompt = %v, want 'Show total revenue by month'", body["prompt"])
	}
}

func TestShorthand_AiGenerateQuery_WithFlags(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := operationFromRealSpec(t, "aiGenerateQuery")

	cmd := buildCommand(op, exec)
	if got := cmd.Flags().Lookup("workbook-url").Value.Type(); got != "boolean" {
		t.Fatalf("--workbook-url help type = %q, want boolean", got)
	}
	cmd.SetArgs([]string{
		"model-uuid", "Revenue query",
		"--run-query", "false",
		"--workbook-url", "true",
		"--current-topic-name", "orders",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["runQuery"] != false {
		t.Errorf("runQuery = %v, want false", body["runQuery"])
	}
	if body["workbookUrl"] != true {
		t.Errorf("workbookUrl = %v, want true", body["workbookUrl"])
	}
	if body["currentTopicName"] != "orders" {
		t.Errorf("currentTopicName = %v, want orders", body["currentTopicName"])
	}
}

func TestShorthand_UsersCreateEmailOnlyBulk(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Users",
		OperationID: "usersCreateEmailOnlyBulk",
		Method:      "POST",
		Path:        "/api/v1/users/email-only/bulk",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"a@co.com,b@co.com,c@co.com"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	users := body["users"].([]interface{})
	if len(users) != 3 {
		t.Fatalf("expected 3 users, got %d", len(users))
	}
	first := users[0].(map[string]interface{})
	if first["email"] != "a@co.com" {
		t.Errorf("users[0].email = %v, want a@co.com", first["email"])
	}
}

func TestShorthand_UsersCreateEmailOnly(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Users",
		OperationID: "usersCreateEmailOnly",
		Method:      "POST",
		Path:        "/api/v1/users/email-only",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"user@example.com"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["email"] != "user@example.com" {
		t.Errorf("email = %v, want user@example.com", body["email"])
	}
}

func TestShorthand_DocumentsTransferOwnership(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Documents",
		OperationID: "documentsTransferOwnership",
		Method:      "PUT",
		Path:        "/api/v1/documents/{identifier}/transfer-ownership",
		PathParams:  []paramInfo{{Name: "identifier", In: "path"}},
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"doc-123", "user-456"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if !strings.Contains(captured.Path, "doc-123") {
		t.Errorf("path = %q, expected to contain doc-123", captured.Path)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["userId"] != "user-456" {
		t.Errorf("userId = %v, want user-456", body["userId"])
	}
}

func TestShorthand_LabelsCreate(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Labels",
		OperationID: "labelsCreate",
		Method:      "POST",
		Path:        "/api/v1/labels",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"important", "--color", "#0366d6"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["name"] != "important" {
		t.Errorf("name = %v, want important", body["name"])
	}
	if body["color"] != "#0366d6" {
		t.Errorf("color = %v, want #0366d6", body["color"])
	}
}

func TestShorthand_FoldersCreate(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Folders",
		OperationID: "foldersCreate",
		Method:      "POST",
		Path:        "/api/v1/folders",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"My Folder", "--scope", "organization"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["name"] != "My Folder" {
		t.Errorf("name = %v, want 'My Folder'", body["name"])
	}
	if body["scope"] != "organization" {
		t.Errorf("scope = %v, want organization", body["scope"])
	}
}

func TestShorthand_ModelsGitSync_FlagsOnly(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Models",
		OperationID: "modelsGitSync",
		Method:      "POST",
		Path:        "/api/v1/models/{modelId}/git/sync",
		PathParams:  []paramInfo{{Name: "modelId", In: "path"}},
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"model-123", "--commit-message", "Update schema"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["commitMessage"] != "Update schema" {
		t.Errorf("commitMessage = %v, want 'Update schema'", body["commitMessage"])
	}
}

func TestShorthand_DocumentsV2Create(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Documents",
		OperationID: "documentsV2Create",
		Method:      "POST",
		Path:        "/api/v2/documents",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"770e8400-e29b-41d4-a716-446655440002", "Q3 Revenue", "--folder-id", "f-1", "--identifier", "q3-rev"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(captured.Body, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["modelId"] != "770e8400-e29b-41d4-a716-446655440002" {
		t.Errorf("modelId = %v, want the positional model ID", body["modelId"])
	}
	if body["name"] != "Q3 Revenue" {
		t.Errorf("name = %v, want 'Q3 Revenue'", body["name"])
	}
	if body["folderId"] != "f-1" {
		t.Errorf("folderId = %v, want f-1", body["folderId"])
	}
	if body["identifier"] != "q3-rev" {
		t.Errorf("identifier = %v, want q3-rev", body["identifier"])
	}
}

func TestShorthand_DocumentsV2PatchDraft(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Documents",
		OperationID: "documentsV2PatchDraft",
		Method:      "PATCH",
		Path:        "/api/v2/documents/{identifier}/draft",
		PathParams:  []paramInfo{{Name: "identifier", In: "path"}},
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"abc123", "--name", "WIP", "--branch-id", "b-1"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["name"] != "WIP" {
		t.Errorf("name = %v, want WIP", body["name"])
	}
	if body["branchId"] != "b-1" {
		t.Errorf("branchId = %v, want b-1", body["branchId"])
	}
}

func TestShorthand_DocumentsV2PatchDraftByIdentifier(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Documents",
		OperationID: "documentsV2PatchDraftByIdentifier",
		Method:      "PATCH",
		Path:        "/api/v2/documents/{identifier}/draft/{draftIdentifier}",
		PathParams:  []paramInfo{{Name: "identifier", In: "path"}, {Name: "draftIdentifier", In: "path"}},
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"abc123", "draft456", "--name", "Edited"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if !strings.Contains(captured.Path, "abc123") || !strings.Contains(captured.Path, "draft456") {
		t.Errorf("path = %q, expected to contain both identifiers", captured.Path)
	}

	var body map[string]interface{}
	json.Unmarshal(captured.Body, &body)
	if body["name"] != "Edited" {
		t.Errorf("name = %v, want Edited", body["name"])
	}
	if _, exists := body["draftIdentifier"]; exists {
		t.Error("path param draftIdentifier should not appear in body")
	}
}

// ---------------------------------------------------------------------------
// Fallback / alias tests
//
// Shorthand is opt-in — users can always pass raw JSON via --body or the
// hidden --json-body alias. These tests verify: (1) --body bypasses
// shorthand and sends JSON verbatim, (2) --json-body works identically,
// (3) using both at once returns an error, and (4) --body still works
// alongside path params on commands that also have shorthand args.
// ---------------------------------------------------------------------------

func TestShorthand_BodyFlagOverride(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiSearchOmniDocs",
		Method:      "POST",
		Path:        "/api/v1/ai/search-omni-docs",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"--body", `{"question":"raw json"}`})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if string(captured.Body) != `{"question":"raw json"}` {
		t.Errorf("body = %q, want raw json passthrough", string(captured.Body))
	}
}

func TestShorthand_JsonBodyAlias(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiSearchOmniDocs",
		Method:      "POST",
		Path:        "/api/v1/ai/search-omni-docs",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"--json-body", `{"question":"via alias"}`})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if string(captured.Body) != `{"question":"via alias"}` {
		t.Errorf("body = %q, want alias passthrough", string(captured.Body))
	}
}

func TestShorthand_BothBodyFlagsError(t *testing.T) {
	exec := func(req APIRequest) error { return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiSearchOmniDocs",
		Method:      "POST",
		Path:        "/api/v1/ai/search-omni-docs",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"--body", `{"a":"b"}`, "--json-body", `{"c":"d"}`})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when both --body and --json-body are set")
	}
	if !strings.Contains(err.Error(), "cannot use both") {
		t.Errorf("error = %q, want 'cannot use both' message", err.Error())
	}
}

// A promoted flag combined with --body is merged into the JSON and wins over
// the same field there; fields the flag doesn't name are kept.
func TestShorthand_BodyWithShorthandFlagMerges(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := operationFromRealSpec(t, "documentsV2PatchDraft")
	cmd := buildCommand(op, exec)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"doc-123", "--branch-id", "b-1", "--name", "flag", "--body", `{"name":"body","description":"kept","n":12345678901234567890}`})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	want := `{"branchId":"b-1","description":"kept","n":12345678901234567890,"name":"flag"}`
	if string(captured.Body) != want {
		t.Errorf("body = %s, want %s", captured.Body, want)
	}
}

// The merge also covers the hidden --json-body alias.
func TestShorthand_JsonBodyWithShorthandFlagMerges(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := operationFromRealSpec(t, "documentsV2PatchDraft")
	cmd := buildCommand(op, exec)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"doc-123", "--summary", "s", "--json-body", `{"name":"x"}`})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"name":"x","summary":"s"}`; string(captured.Body) != want {
		t.Errorf("body = %s, want %s", captured.Body, want)
	}
}

// Only a JSON object can take promoted fields.
func TestShorthand_BodyMergeNeedsObject(t *testing.T) {
	op := operationFromRealSpec(t, "documentsV2PatchDraft")
	cmd := buildCommand(op, func(req APIRequest) error { t.Fatal("executor should not run"); return nil })
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{"doc-123", "--name", "n", "--body", `[1,2]`})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "must be a JSON object") {
		t.Fatalf("err = %v, want a JSON-object error", err)
	}
}

// Verify that --body still works for operations with a shorthand when
// the user provides path params + --body but no shorthand positional arg.
func TestShorthand_BodyWithPathParams(t *testing.T) {
	var captured APIRequest
	exec := func(req APIRequest) error { captured = req; return nil }

	op := &operationInfo{
		Tag:         "Documents",
		OperationID: "documentsTransferOwnership",
		Method:      "PUT",
		Path:        "/api/v1/documents/{identifier}/transfer-ownership",
		PathParams:  []paramInfo{{Name: "identifier", In: "path"}},
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	cmd.SetArgs([]string{"doc-123", "--body", `{"userId":"user-789"}`})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if string(captured.Body) != `{"userId":"user-789"}` {
		t.Errorf("body = %q, want raw json passthrough", string(captured.Body))
	}
}

// ---------------------------------------------------------------------------
// Help text tests
//
// Verify that shorthand registration updates the command's help output:
// the Example field should show both shorthand and JSON body usage, and
// the Use string should include placeholder names for shorthand args
// (e.g. "<question>", "<model-id> <prompt>").
// ---------------------------------------------------------------------------

func TestShorthand_HelpContainsExamples(t *testing.T) {
	exec := func(req APIRequest) error { return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiSearchOmniDocs",
		Method:      "POST",
		Path:        "/api/v1/ai/search-omni-docs",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	if !strings.Contains(cmd.Example, "Shorthand") {
		t.Error("Example should contain shorthand example")
	}
	if !strings.Contains(cmd.Example, "JSON body") {
		t.Error("Example should contain JSON body example")
	}
	if !strings.Contains(cmd.Example, "search-omni-docs") {
		t.Error("Example should contain the command name in examples")
	}
}

// Promoted flags merge into --body (see TestShorthand_BodyWithShorthandFlagMerges).
// The help text has to say so, from both sides: on every promoted flag, and on
// --body itself. Flag types come from the request schema, so this walks the
// real spec and asserts the note lands regardless of the type Cobra prints.
func TestShorthand_BodyMergeNoteEverywhere(t *testing.T) {
	ops := operationsFromRealSpec(t)
	sawBooleanFlag := false

	for opID, sh := range bodyShorthands {
		op, ok := ops[opID]
		if !ok {
			t.Errorf("%s: operation is not present in the OpenAPI spec", opID)
			continue
		}
		cmd := buildCommand(op, func(req APIRequest) error { return nil })

		for _, f := range sh.Flags {
			flag := cmd.Flags().Lookup(f.FlagName)
			if flag == nil {
				t.Errorf("%s: missing promoted flag --%s", opID, f.FlagName)
				continue
			}
			if flag.Value.Type() == "boolean" {
				sawBooleanFlag = true
			}
			if !strings.HasSuffix(flag.Usage, bodyMergeSuffix) {
				t.Errorf("%s: --%s (type %s) usage = %q, want suffix %q",
					opID, f.FlagName, flag.Value.Type(), flag.Usage, bodyMergeSuffix)
			}
			if !strings.Contains(flag.Usage, f.Description) {
				t.Errorf("%s: --%s usage = %q, want it to keep its description", opID, f.FlagName, flag.Usage)
			}
			if f.Input != "" && !strings.Contains(flag.Usage, "@path") {
				t.Errorf("%s: --%s usage = %q, want it to mention @path", opID, f.FlagName, flag.Usage)
			}
		}

		bodyUsage := cmd.Flags().Lookup("body").Usage
		hasNote := strings.Contains(bodyUsage, "merged into it")
		if hasNote != (len(sh.Flags) > 0) {
			t.Errorf("%s: --body usage = %q, merge note present = %v, want %v", opID, bodyUsage, hasNote, len(sh.Flags) > 0)
		}
	}

	// Guard against this test silently degenerating into a string-only check
	// if schema-derived typing ever stops resolving.
	if !sawBooleanFlag {
		t.Error("expected at least one boolean-typed promoted flag (e.g. --run-query); schema typing may have regressed")
	}
}

// ---------------------------------------------------------------------------
// App shorthands: --html / --settings / --html-edits read @file like --body.
// ---------------------------------------------------------------------------

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runShorthand(t *testing.T, opID string, args ...string) (APIRequest, error) {
	t.Helper()
	var captured APIRequest
	cmd := buildCommand(operationFromRealSpec(t, opID), func(req APIRequest) error { captured = req; return nil })
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	return captured, cmd.Execute()
}

func TestShorthand_PutAppHTMLFromFile(t *testing.T) {
	html := "<!DOCTYPE html>\n<script>const re = /\\s+/; if (a < b && c > d) {}</script>\n"
	path := writeTemp(t, "app.html", html)

	req, err := runShorthand(t, "documentsPutAppAutoDraft", "doc-1", "--html", "@"+path)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if req.Path != "/api/v2/documents/doc-1/draft/app" {
		t.Errorf("path = %q", req.Path)
	}
	if strings.Contains(string(req.Body), `\u003c`) {
		t.Errorf("body HTML-escaped markup: %s", req.Body)
	}
	var got map[string]string
	if err := json.Unmarshal(req.Body, &got); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if got["html"] != html {
		t.Errorf("html = %q, want the file's bytes %q", got["html"], html)
	}
}

func TestShorthand_PutAppHTMLLiteral(t *testing.T) {
	req, err := runShorthand(t, "documentsPutApp", "doc-1", "draft-2", "--html", "<p>hi</p>")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"html":"<p>hi</p>"}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}
}

func TestShorthand_PutAppSettingsInlineAndFile(t *testing.T) {
	path := writeTemp(t, "settings.json", `{"allowDownloads":true}`)
	req, err := runShorthand(t, "documentsPutAppAutoDraft", "doc-1", "--html", "<p/>", "--settings", "@"+path)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"html":"<p/>","settings":{"allowDownloads":true}}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}

	req, err = runShorthand(t, "documentsPutAppAutoDraft", "doc-1", "--html", "<p/>", "--settings", `{"allowClipboard":true}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"html":"<p/>","settings":{"allowClipboard":true}}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}
}

func TestShorthand_PutAppSettingsInvalidJSON(t *testing.T) {
	trailingFile := writeTemp(t, "trailing.json", `{"allowDownloads":true}]`)
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"syntax error", []string{"--html", "<p/>", "--settings", "{nope"}},
		{"explicit empty", []string{"--html", "<p/>", "--settings", ""}},
		{"explicit empty with body", []string{"--body", `{"html":"<p/>","settings":{"allowDownloads":true}}`, "--settings", ""}},
		{"trailing bracket inline", []string{"--html", "<p/>", "--settings", `{"allowDownloads":true}]`}},
		{"trailing bracket file", []string{"--html", "<p/>", "--settings", "@" + trailingFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runShorthand(t, "documentsPutAppAutoDraft", append([]string{"doc-1"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), "--settings expects JSON") {
				t.Fatalf("err = %v, want a --settings JSON error", err)
			}
		})
	}
}

// An explicitly empty string flag overrides the same field in --body rather
// than being silently dropped.
func TestShorthand_BodyMergePreservesExplicitEmptyString(t *testing.T) {
	req, err := runShorthand(t, "documentsV2PatchDraft", "doc-1",
		"--body", `{"name":"keep","description":"old"}`, "--description", "")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"description":"","name":"keep"}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}
}

// Passing a bare file path to a JSON flag without "@" points the caller at @path.
func TestShorthand_JSONFlagBarePathHint(t *testing.T) {
	path := writeTemp(t, "settings.json", `{"allowDownloads":true}`)
	_, err := runShorthand(t, "documentsPutAppAutoDraft", "doc-1", "--html", "<p/>", "--settings", path)
	if err == nil {
		t.Fatal("expected error for bare file path on --settings")
	}
	if !strings.Contains(err.Error(), "looks like a file path") || !strings.Contains(err.Error(), "--settings @"+path) {
		t.Fatalf("err = %q, want bare-path hint suggesting --settings @%s", err, path)
	}
}

// Merging into --body only applies flags the caller actually passed, so an
// untouched flag with a non-empty Default cannot overwrite --body.
func TestShorthand_BodyMergeSkipsUnchangedDefaults(t *testing.T) {
	sh := &BodyShorthand{
		Flags: []FlagMapping{
			{FlagName: "name", FieldPath: "name"},
			{FlagName: "scope", FieldPath: "scope", Default: "restricted"},
		},
	}
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("name", "", "")
	cmd.Flags().String("scope", "restricted", "")
	if err := cmd.Flags().Set("name", "override"); err != nil {
		t.Fatal(err)
	}

	merged, err := mergeIntoBody(sh, cmd, nil, `{"name":"old","scope":"organization"}`, "body")
	if err != nil {
		t.Fatalf("mergeIntoBody: %v", err)
	}
	if want := `{"name":"override","scope":"organization"}`; string(merged) != want {
		t.Errorf("merged = %s, want %s", merged, want)
	}
}

// The shorthand flag wins over the same field in --body.
func TestShorthand_PutAppHTMLOverridesBody(t *testing.T) {
	path := writeTemp(t, "app.html", "<p>file</p>")
	req, err := runShorthand(t, "documentsPutAppAutoDraft", "doc-1",
		"--body", `{"html":"<p>body</p>","settings":{"allowDownloads":true}}`, "--html", "@"+path)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"html":"<p>file</p>","settings":{"allowDownloads":true}}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}
}

func TestShorthand_FlagInputErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing file", []string{"--html", "@/no/such/app.html"}, "not found"},
		{"empty path", []string{"--html", "@"}, "no file path"},
		{"empty file", []string{"--html", "@" + writeTemp(t, "empty.html", "  \n")}, "nothing read"},
		{"two stdin flags", []string{"--html", "@-", "--settings", "@-"}, "both read stdin"},
		{"body and flag on stdin", []string{"--body", "-", "--html", "@-"}, "both read stdin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runShorthand(t, "documentsPutAppAutoDraft", append([]string{"doc-1"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestShorthand_PatchAppHTMLEdits(t *testing.T) {
	path := writeTemp(t, "edits.json", `[{"oldText":"a","newText":"b"}]`)
	req, err := runShorthand(t, "documentsPatchAppAutoDraft", "doc-1", "--html-edits", "@"+path)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"htmlEdits":[{"newText":"b","oldText":"a"}]}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}
}

// Dotted field paths build nested objects, and merge into an existing one.
func TestShorthand_V2CreateAppHTML(t *testing.T) {
	path := writeTemp(t, "app.html", "<p>app</p>")
	req, err := runShorthand(t, "documentsV2Create", "model-1", "My App", "--app-html", "@"+path)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"app":{"html":"<p>app</p>"},"modelId":"model-1","name":"My App"}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}

	req, err = runShorthand(t, "documentsV2Create",
		"--body", `{"modelId":"m","name":"n","app":{"settings":{"allowDownloads":true}}}`, "--app-html", "@"+path)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if want := `{"app":{"html":"<p>app</p>","settings":{"allowDownloads":true}},"modelId":"m","name":"n"}`; string(req.Body) != want {
		t.Errorf("body = %s, want %s", req.Body, want)
	}

	_, err = runShorthand(t, "documentsV2Create", "--body", `{"app":"x"}`, "--app-html", "@"+path)
	if err == nil || !strings.Contains(err.Error(), "not an object") {
		t.Fatalf("err = %v, want a not-an-object error", err)
	}
}

func TestShorthand_UseStringContainsArgs(t *testing.T) {
	exec := func(req APIRequest) error { return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiSearchOmniDocs",
		Method:      "POST",
		Path:        "/api/v1/ai/search-omni-docs",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	if !strings.Contains(cmd.Use, "<question>") {
		t.Errorf("Use = %q, expected to contain <question>", cmd.Use)
	}
}

func TestShorthand_UseStringContainsMultipleArgs(t *testing.T) {
	exec := func(req APIRequest) error { return nil }

	op := &operationInfo{
		Tag:         "AI",
		OperationID: "aiGenerateQuery",
		Method:      "POST",
		Path:        "/api/v1/ai/generate-query",
		HasBody:     true,
	}

	cmd := buildCommand(op, exec)
	if !strings.Contains(cmd.Use, "<model-id>") {
		t.Errorf("Use = %q, expected to contain <model-id>", cmd.Use)
	}
	if !strings.Contains(cmd.Use, "<prompt>") {
		t.Errorf("Use = %q, expected to contain <prompt>", cmd.Use)
	}
}

// ---------------------------------------------------------------------------
// Verify all registered shorthands reference valid operations
//
// Guards against registry drift: checks that the shorthand count matches
// expectations, and that every registered shorthand can be applied to a
// command without panics — arg placeholders appear in Use, and all
// promoted flags are registered on the command.
// ---------------------------------------------------------------------------

func TestShorthand_RegistryNotEmpty(t *testing.T) {
	if len(bodyShorthands) == 0 {
		t.Fatal("bodyShorthands registry is empty")
	}
	if len(bodyShorthands) != 22 {
		t.Errorf("expected 22 shorthand entries, got %d", len(bodyShorthands))
	}
}

// Verify each shorthand builds a valid command with the real spec.
func TestShorthand_AllEntriesBuildSuccessfully(t *testing.T) {
	for opID, sh := range bodyShorthands {
		// Construct a minimal operationInfo
		op := &operationInfo{
			Tag:         "test",
			OperationID: opID,
			Method:      "POST",
			Path:        "/test",
			HasBody:     true,
		}

		cmd := buildCommand(op, func(req APIRequest) error { return nil })

		// Verify shorthand args appear in Use
		for _, a := range sh.Args {
			if !strings.Contains(cmd.Use, "<"+a.Name+">") {
				t.Errorf("%s: Use=%q missing <%s>", opID, cmd.Use, a.Name)
			}
		}

		// Verify promoted flags exist
		for _, f := range sh.Flags {
			if cmd.Flags().Lookup(f.FlagName) == nil {
				t.Errorf("%s: missing promoted flag --%s", opID, f.FlagName)
			}
		}
	}
}

func TestShorthand_AllMappedFieldsExistInSpec(t *testing.T) {
	ops := operationsFromRealSpec(t)
	for opID, sh := range bodyShorthands {
		op, ok := ops[opID]
		if !ok {
			t.Errorf("%s: operation is not present in the OpenAPI spec", opID)
			continue
		}
		for _, arg := range sh.Args {
			if _, err := resolveField(op.BodySchema, arg.FieldPath, "field"); err != nil {
				t.Errorf("%s: positional field %q is not present in the request schema: %v", opID, arg.FieldPath, err)
			}
		}
		for _, flag := range sh.Flags {
			if _, err := shorthandFieldType(op.BodySchema, flag.FieldPath); err != nil {
				t.Errorf("%s: flag --%s: %v", opID, flag.FlagName, err)
			}
		}
	}
}
