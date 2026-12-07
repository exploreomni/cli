package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/pb33f/libopenapi/datamodel/high/base"
	"github.com/spf13/cobra"
)

// ArgMapping describes how a positional arg maps to a JSON body field.
type ArgMapping struct {
	Name        string // display name for <arg> in usage
	FieldPath   string // JSON field name
	Description string
	Transform   string // "string", "uuid", "email-list"
}

// FlagMapping describes an optional body field exposed as a CLI flag.
type FlagMapping struct {
	FlagName    string // CLI flag name
	FieldPath   string // JSON field name
	Description string
	Default     string
	// Input is "" for a plain value; inputText or inputJSON let the value be
	// read from a file with @path (@- for stdin).
	Input string
}

// shorthandFlagValue keeps promoted body flags value-taking (so both
// `--flag true` and `--flag false` work) while exposing the OpenAPI type in
// Cobra's help output. The raw token is converted when the JSON body is built.
type shorthandFlagValue struct {
	value    string
	typeName string
}

func (v *shorthandFlagValue) Set(value string) error {
	v.value = value
	return nil
}

func (v *shorthandFlagValue) String() string {
	if v == nil {
		return ""
	}
	return v.value
}

func (v *shorthandFlagValue) Type() string {
	if v.typeName == "" {
		return "string"
	}
	return v.typeName
}

// BodyShorthand defines how a single operation's body can be simplified.
type BodyShorthand struct {
	OperationID  string
	Args         []ArgMapping
	Flags        []FlagMapping
	ExampleShort string
	ExampleJSON  string
}

// bodyShorthands maps operationId to its shorthand definition.
var bodyShorthands = map[string]*BodyShorthand{
	// Tier 1: AI commands
	"aiSearchOmniDocs": {
		Args: []ArgMapping{
			{Name: "question", FieldPath: "question", Description: "natural language question about Omni", Transform: "string"},
		},
		ExampleShort: `omni ai search-omni-docs "How do I add a format to a dimension?"`,
		ExampleJSON:  `omni ai search-omni-docs --body '{"question":"How do I add a format to a dimension?"}'`,
	},
	"aiGenerateQuery": {
		Args: []ArgMapping{
			{Name: "model-id", FieldPath: "modelId", Description: "UUID of the shared model", Transform: "string"},
			{Name: "prompt", FieldPath: "prompt", Description: "natural language query prompt", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "run-query", FieldPath: "runQuery", Description: "execute the generated query (server default: true)"},
			{FlagName: "user-id", FieldPath: "userId", Description: "user ID to execute as"},
			{FlagName: "workbook-url", FieldPath: "workbookUrl", Description: "create a workbook with the generated query and return its URL"},
			{FlagName: "current-topic-name", FieldPath: "currentTopicName", Description: "topic name to scope query generation"},
			{FlagName: "branch-id", FieldPath: "branchId", Description: "branch ID for the model"},
		},
		ExampleShort: `omni ai generate-query 770e8400-e29b-41d4-a716-446655440002 "Show total revenue by month"`,
		ExampleJSON:  `omni ai generate-query --body '{"modelId":"770e8400-...","prompt":"Show total revenue by month"}'`,
	},
	"aiPickTopic": {
		Args: []ArgMapping{
			{Name: "model-id", FieldPath: "modelId", Description: "UUID of the shared model", Transform: "string"},
			{Name: "prompt", FieldPath: "prompt", Description: "natural language prompt", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "user-id", FieldPath: "userId", Description: "user ID to execute as"},
			{FlagName: "branch-id", FieldPath: "branchId", Description: "branch ID for the model"},
		},
		ExampleShort: `omni ai pick-topic 770e8400-e29b-41d4-a716-446655440002 "How many orders last month?"`,
		ExampleJSON:  `omni ai pick-topic --body '{"modelId":"770e8400-...","prompt":"How many orders last month?"}'`,
	},
	"aiJobSubmit": {
		Args: []ArgMapping{
			{Name: "model-id", FieldPath: "modelId", Description: "UUID of the shared model", Transform: "string"},
			{Name: "prompt", FieldPath: "prompt", Description: "natural language prompt", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "topic-name", FieldPath: "topicName", Description: "topic name to scope the query"},
			{FlagName: "branch-id", FieldPath: "branchId", Description: "branch ID for the model"},
			{FlagName: "conversation-id", FieldPath: "conversationId", Description: "conversation ID to continue"},
			{FlagName: "webhook-url", FieldPath: "webhookUrl", Description: "webhook URL for job completion"},
			{FlagName: "webhook-signing-secret", FieldPath: "webhookSigningSecret", Description: "webhook signing secret"},
			{FlagName: "progress-webhook-enabled", FieldPath: "progressWebhookEnabled", Description: "enable progress webhooks"},
		},
		ExampleShort: `omni ai job-submit 770e8400-e29b-41d4-a716-446655440002 "Top 5 products by revenue"`,
		ExampleJSON:  `omni ai job-submit --body '{"modelId":"770e8400-...","prompt":"Top 5 products by revenue"}'`,
	},

	// Tier 2: User commands
	"usersCreateEmailOnly": {
		Args: []ArgMapping{
			{Name: "email", FieldPath: "email", Description: "email address for the new user", Transform: "string"},
		},
		ExampleShort: `omni users create-email-only user@example.com`,
		ExampleJSON:  `omni users create-email-only --body '{"email":"user@example.com"}'`,
	},
	"usersCreateEmailOnlyBulk": {
		Args: []ArgMapping{
			{Name: "emails", FieldPath: "users", Description: "comma-separated list of email addresses", Transform: "email-list"},
		},
		ExampleShort: `omni users create-email-only-bulk "a@co.com,b@co.com,c@co.com"`,
		ExampleJSON:  `omni users create-email-only-bulk --body '{"users":[{"email":"a@co.com"},{"email":"b@co.com"}]}'`,
	},

	// Tier 3: Single required field → positional arg
	"documentsMove": {
		Args: []ArgMapping{
			{Name: "folder-path", FieldPath: "folderPath", Description: "destination folder path (use \"null\" for root)", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "scope", FieldPath: "scope", Description: "access scope: restricted or organization"},
		},
		ExampleShort: `omni documents move <identifier> "/my/folder"`,
		ExampleJSON:  `omni documents move <identifier> --body '{"folderPath":"/my/folder","scope":"organization"}'`,
	},
	"documentsDuplicate": {
		Args: []ArgMapping{
			{Name: "name", FieldPath: "name", Description: "name for the duplicated document", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "folder-path", FieldPath: "folderPath", Description: "destination folder path"},
			{FlagName: "scope", FieldPath: "scope", Description: "access scope: restricted or organization"},
		},
		ExampleShort: `omni documents duplicate <identifier> "Copy of Dashboard"`,
		ExampleJSON:  `omni documents duplicate <identifier> --body '{"name":"Copy of Dashboard"}'`,
	},
	"documentsTransferOwnership": {
		Args: []ArgMapping{
			{Name: "user-id", FieldPath: "userId", Description: "membership ID of the new owner", Transform: "string"},
		},
		ExampleShort: `omni documents transfer-ownership <identifier> 987fcdeb-51a2-43d7-9b56-254415f67890`,
		ExampleJSON:  `omni documents transfer-ownership <identifier> --body '{"userId":"987fcdeb-..."}'`,
	},
	"schedulesTransferOwnership": {
		Args: []ArgMapping{
			{Name: "user-id", FieldPath: "userId", Description: "UUID of the new owner", Transform: "string"},
		},
		ExampleShort: `omni schedules transfer-ownership <schedule-id> 987fcdeb-51a2-43d7-9b56-254415f67890`,
		ExampleJSON:  `omni schedules transfer-ownership <schedule-id> --body '{"userId":"987fcdeb-..."}'`,
	},
	"modelsMigrate": {
		Args: []ArgMapping{
			{Name: "target-model-id", FieldPath: "targetModelId", Description: "target model ID to migrate to", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "branch-name", FieldPath: "branchName", Description: "branch name for the target model"},
			{FlagName: "commit-message", FieldPath: "commitMessage", Description: "commit message for git sync"},
			{FlagName: "git-ref", FieldPath: "gitRef", Description: "git reference"},
		},
		ExampleShort: `omni models migrate <model-id> <target-model-id>`,
		ExampleJSON:  `omni models migrate <model-id> --body '{"targetModelId":"..."}'`,
	},
	"modelsBranchDbt": {
		Args: []ArgMapping{
			{Name: "dbt-environment-id", FieldPath: "dbt_environment_id", Description: "ID of the dbt environment", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "dbt-git-branch", FieldPath: "dbt_git_branch", Description: "git branch for the dbt environment"},
		},
		ExampleShort: `omni models branch-dbt <model-id> <branch-name> 123e4567-e89b-12d3-a456-426614174000`,
		ExampleJSON:  `omni models branch-dbt <model-id> <branch-name> --body '{"dbt_environment_id":"123e4567-..."}'`,
	},
	"labelsCreate": {
		Args: []ArgMapping{
			{Name: "name", FieldPath: "name", Description: "label name", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "color", FieldPath: "color", Description: "hex color (e.g. #0366d6)"},
			{FlagName: "description", FieldPath: "description", Description: "label description"},
		},
		ExampleShort: `omni labels create "important"`,
		ExampleJSON:  `omni labels create --body '{"name":"important","color":"#0366d6"}'`,
	},
	"foldersCreate": {
		Args: []ArgMapping{
			{Name: "name", FieldPath: "name", Description: "folder name", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "parent-folder-id", FieldPath: "parentFolderId", Description: "parent folder ID (omit for root)"},
			{FlagName: "scope", FieldPath: "scope", Description: "share scope: organization or restricted"},
		},
		ExampleShort: `omni folders create "My New Folder"`,
		ExampleJSON:  `omni folders create --body '{"name":"My New Folder"}'`,
	},

	// Tier 4: Flags-only promotion (no new positional args)
	"modelsGitSync": {
		Flags: []FlagMapping{
			{FlagName: "commit-message", FieldPath: "commitMessage", Description: "commit message for the git sync"},
		},
		ExampleShort: `omni models git-sync <model-id> --commit-message "Update schema"`,
		ExampleJSON:  `omni models git-sync <model-id> --body '{"commitMessage":"Update schema"}'`,
	},

	// v2 documents. Metadata fields are promoted to flags; the heavy nested
	// content (containers / controls / queryPresentations / settings) stays
	// on --body/stdin.
	//
	// A v2-get response is a starting point for a draft PATCH body, NOT a
	// guaranteed clean round-trip: the response carries read-only/derived keys
	// the PATCH validator rejects (e.g. `hidden` on filter configs, and
	// per-tile keys such as calculations / column_totals / fill_fields /
	// pivots / row_totals / userEditedSQL / chartType / visType / fields /
	// config), so expect to strip fields until the PATCH is accepted. Tiles
	// (queryPresentations.data.<n>) and controls (controls.data.<id>) are
	// replace-whole — send the complete object, never a partial — and
	// queryPresentations.order must enumerate every presentation key. A 200 is
	// not proof the content survived; re-read with v2-get and check visConfig.
	"documentsV2Create": {
		Args: []ArgMapping{
			{Name: "model-id", FieldPath: "modelId", Description: "UUID of the model the document is built on", Transform: "string"},
			{Name: "name", FieldPath: "name", Description: "name for the new document", Transform: "string"},
		},
		Flags: []FlagMapping{
			{FlagName: "identifier", FieldPath: "identifier", Description: "identifier for the new document (server-minted if omitted)"},
			{FlagName: "description", FieldPath: "description", Description: "document description"},
			{FlagName: "folder-id", FieldPath: "folderId", Description: "destination folder ID (omit for the root folder)"},
			{FlagName: "app-html", FieldPath: "app.html", Description: "create an app document with this HTML", Input: inputText},
			{FlagName: "app-settings", FieldPath: "app.settings", Description: "app settings for --app-html", Input: inputJSON},
		},
		ExampleShort: `omni documents v2-create 770e8400-e29b-41d4-a716-446655440002 "Q3 Revenue"`,
		ExampleJSON:  `omni documents v2-create --body '{"modelId":"770e8400-...","name":"Q3 Revenue"}'`,
	},
	"documentsV2PatchDraft": {
		Flags: []FlagMapping{
			{FlagName: "name", FieldPath: "name", Description: "document name"},
			{FlagName: "description", FieldPath: "description", Description: "document description"},
			{FlagName: "summary", FieldPath: "summary", Description: "what this patch changes; written to the history audit trail"},
			{FlagName: "branch-id", FieldPath: "branchId", Description: "branch the new draft is created on (omit for the main workspace)"},
		},
		ExampleShort: `omni documents v2-patch-draft <identifier> --name "WIP title"`,
		ExampleJSON:  `omni documents v2-patch-draft <identifier> --body '{"name":"WIP title"}'`,
	},
	"documentsV2PatchDraftByIdentifier": {
		Flags: []FlagMapping{
			{FlagName: "name", FieldPath: "name", Description: "document name"},
			{FlagName: "description", FieldPath: "description", Description: "document description"},
			{FlagName: "summary", FieldPath: "summary", Description: "what this patch changes; written to the history audit trail"},
		},
		ExampleShort: `omni documents v2-patch-draft-by-identifier <identifier> <draft-identifier> --name "Edited"`,
		ExampleJSON:  `omni documents v2-patch-draft-by-identifier <identifier> <draft-identifier> --body '{"name":"Edited"}'`,
	},

	// Apps. The HTML is a whole document, which is miserable to escape into a
	// JSON string by hand, so it gets a flag that reads @file like --body does.
	"documentsPutAppAutoDraft": {
		Flags: []FlagMapping{
			{FlagName: "html", FieldPath: "html", Description: "the complete app HTML document", Input: inputText},
			{FlagName: "settings", FieldPath: "settings", Description: "app settings (replaces the current ones; omit to keep them)", Input: inputJSON},
		},
		ExampleShort: `omni documents put-app-auto-draft <identifier> --html @app.html`,
		ExampleJSON:  `omni documents put-app-auto-draft <identifier> --body '{"html":"<!DOCTYPE html>..."}'`,
	},
	"documentsPutApp": {
		Flags: []FlagMapping{
			{FlagName: "html", FieldPath: "html", Description: "the complete app HTML document", Input: inputText},
			{FlagName: "settings", FieldPath: "settings", Description: "app settings (replaces the current ones; omit to keep them)", Input: inputJSON},
		},
		ExampleShort: `omni documents put-app <identifier> <draft-identifier> --html @app.html`,
		ExampleJSON:  `omni documents put-app <identifier> <draft-identifier> --body '{"html":"<!DOCTYPE html>..."}'`,
	},
	"documentsPatchAppAutoDraft": {
		Flags: []FlagMapping{
			{FlagName: "html-edits", FieldPath: "htmlEdits", Description: "targeted edits to the current HTML, applied in order", Input: inputJSON},
			{FlagName: "settings", FieldPath: "settings", Description: "app settings (replaces the current ones; omit to keep them)", Input: inputJSON},
		},
		ExampleShort: `omni documents patch-app-auto-draft <identifier> --html-edits @edits.json`,
		ExampleJSON:  `omni documents patch-app-auto-draft <identifier> --body '{"htmlEdits":[...]}'`,
	},
	"documentsPatchApp": {
		Flags: []FlagMapping{
			{FlagName: "html-edits", FieldPath: "htmlEdits", Description: "targeted edits to the current HTML, applied in order", Input: inputJSON},
			{FlagName: "settings", FieldPath: "settings", Description: "app settings (replaces the current ones; omit to keep them)", Input: inputJSON},
		},
		ExampleShort: `omni documents patch-app <identifier> <draft-identifier> --html-edits @edits.json`,
		ExampleJSON:  `omni documents patch-app <identifier> <draft-identifier> --body '{"htmlEdits":[...]}'`,
	},
}

// bodyMergeSuffix is appended to every promoted flag's help text. Promoted
// flags may be combined with --body / --json-body: the JSON is parsed and each
// promoted flag that was given is set on top of it (see applyBodyShorthand).
const bodyMergeSuffix = " (overrides the same field in --body)"

// Promoted flag input kinds (FlagMapping.Input).
const (
	// inputText takes the value as literal text, or reads it from a file with
	// @path (@- for stdin) — the same convention as --body.
	inputText = "text"
	// inputJSON takes a JSON value, inline or from @path (@- for stdin).
	inputJSON = "json"
)

// GetBodyShorthand returns the shorthand for an operation, or nil if none exists.
func GetBodyShorthand(operationID string) *BodyShorthand {
	return bodyShorthands[operationID]
}

// applyBodyShorthand modifies a cobra command to support shorthand positional args
// and promoted flags as alternatives to --body.
func applyBodyShorthand(cmd *cobra.Command, op *operationInfo, sh *BodyShorthand) {
	numPathParams := len(op.PathParams)

	// Extend the Use string with shorthand arg placeholders
	for _, a := range sh.Args {
		cmd.Use += " <" + a.Name + ">"
	}

	// Keep promoted flags value-taking so callers can use an explicit value such
	// as `--run-query false`, but show their schema type in help. assembleBody
	// uses the same request schema to encode the JSON value. The merge note is
	// appended here, for every flag regardless of type, rather than baked into
	// each Description literal so the help text can't drift from the runtime
	// behavior below.
	//
	// FlagName is the canonical kebab-case spelling. Registration goes through
	// the flag set's normalization function (installed in buildCommand), so
	// --branchid / --branchId / --branch_id reach the same flag, as do the
	// Lookup and Changed calls below.
	for _, f := range sh.Flags {
		fieldType, err := shorthandFieldType(op.BodySchema, f.FieldPath)
		if err != nil {
			fieldType = "string"
		}
		usage := f.Description
		switch f.Input {
		case inputText:
			usage += "; @path reads it from a file, @- from stdin"
		case inputJSON:
			fieldType = "json"
			usage += ", as JSON; @path reads it from a file, @- from stdin"
		}
		cmd.Flags().Var(&shorthandFlagValue{value: f.Default, typeName: fieldType}, f.FlagName, flagUsage(usage+bodyMergeSuffix))
	}

	// Say the same thing from the other side: --body's own description on a
	// shorthand-bearing command says promoted flags are merged on top.
	if len(sh.Flags) > 0 {
		if bodyFlag := cmd.Flags().Lookup("body"); bodyFlag != nil {
			bodyFlag.Usage += "; this command's promoted field flags are merged into it and win over the same field"
		}
	}

	// Replace the Args validator with a flexible one
	cmd.Args = flexibleArgs(numPathParams, len(sh.Args))

	// Wrap the original RunE to assemble body from shorthand args
	originalRunE := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Body mode goes by whether the flag was typed, not by its value: an
		// explicitly empty --body is a typo, not an invitation to assemble one
		// from shorthand input. The generated RunE reports it like every other
		// command does, as it does --body together with --json-body.
		if bodyFlagUsed(cmd) {
			if !shorthandFlagsUsed(cmd, sh) || (cmd.Flags().Changed("body") && cmd.Flags().Changed("json-body")) {
				return originalRunE(cmd, args[:numPathParams])
			}
			flagName := "body"
			if cmd.Flags().Changed("json-body") {
				flagName = "json-body"
			}
			raw, _ := cmd.Flags().GetString(flagName)
			merged, err := mergeIntoBody(sh, cmd, op.BodySchema, raw, flagName)
			if err != nil {
				cmd.SilenceUsage = true
				return err
			}
			if err := cmd.Flags().Set(flagName, string(merged)); err != nil {
				return err
			}
			return originalRunE(cmd, args[:numPathParams])
		}

		// Assemble body from shorthand args and promoted flags
		body, err := assembleBody(sh, args, numPathParams, cmd, op.BodySchema)
		if err != nil {
			cmd.SilenceUsage = true
			return err
		}

		// Set the body flag so the original RunE picks it up
		if err := cmd.Flags().Set("body", string(body)); err != nil {
			return err
		}

		return originalRunE(cmd, args[:numPathParams])
	}

	// Set examples using cobra's dedicated Example field
	cmd.Example = fmt.Sprintf("  # Shorthand\n  %s\n\n  # Equivalent JSON body\n  %s",
		sh.ExampleShort, sh.ExampleJSON)
}

// flexibleArgs returns a positional args validator that accepts either:
// - numPathParams args (when --body or --json-body is provided)
// - numPathParams + numShorthandArgs args (when using shorthand mode)
func flexibleArgs(numPathParams, numShorthandArgs int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if bodyFlagUsed(cmd) {
			if len(args) != numPathParams {
				return fmt.Errorf("accepts %d arg(s) when --body is used, received %d", numPathParams, len(args))
			}
			return nil
		}

		expected := numPathParams + numShorthandArgs
		if numShorthandArgs == 0 {
			// Flags-only shorthand: same arg count as path params
			if len(args) != numPathParams {
				return fmt.Errorf("accepts %d arg(s), received %d", numPathParams, len(args))
			}
			return nil
		}

		if len(args) != expected {
			return fmt.Errorf("accepts %d arg(s), received %d", expected, len(args))
		}
		return nil
	}
}

// bodyFlagUsed reports whether the caller typed --body or --json-body, whatever
// value they gave it.
func bodyFlagUsed(cmd *cobra.Command) bool {
	return cmd.Flags().Changed("body") || cmd.Flags().Changed("json-body")
}

// shorthandFlagsUsed reports whether the caller typed any promoted flag.
func shorthandFlagsUsed(cmd *cobra.Command, sh *BodyShorthand) bool {
	for _, f := range sh.Flags {
		if cmd.Flags().Changed(f.FlagName) {
			return true
		}
	}
	return false
}

// readsStdin reports whether a --body-style value reads stdin.
func readsStdin(raw string) bool {
	return raw == "-" || raw == "@-"
}

// mergeIntoBody parses the --body / --json-body value raw and sets every
// promoted flag the caller gave on top of it, so a flag wins over the same
// field in the JSON. The body must be a JSON object.
func mergeIntoBody(sh *BodyShorthand, cmd *cobra.Command, bodySchema *base.SchemaProxy, raw, flagName string) ([]byte, error) {
	if readsStdin(raw) {
		for _, f := range sh.Flags {
			if f.Input != "" && cmd.Flags().Changed(f.FlagName) && cmd.Flags().Lookup(f.FlagName).Value.String() == "@-" {
				return nil, fmt.Errorf("--%s and --%s both read stdin; read one of them from a file instead", flagName, f.FlagName)
			}
		}
	}
	data, err := resolveBody(raw, flagName)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var body map[string]interface{}
	if err := dec.Decode(&body); err != nil || body == nil {
		return nil, fmt.Errorf("--%s must be a JSON object to merge promoted field flags into it", flagName)
	}
	if err := applyPromotedFlags(body, sh, cmd, bodySchema, true); err != nil {
		return nil, err
	}
	return encodeBody(body)
}

// assembleBody builds a JSON body from shorthand positional args and promoted flags.
func assembleBody(sh *BodyShorthand, args []string, pathParamCount int, cmd *cobra.Command, bodySchema *base.SchemaProxy) ([]byte, error) {
	body := map[string]interface{}{}

	shorthandArgs := args[pathParamCount:]
	for i, mapping := range sh.Args {
		if i >= len(shorthandArgs) {
			break
		}
		val := shorthandArgs[i]
		switch mapping.Transform {
		case "string", "uuid":
			body[mapping.FieldPath] = val
		case "email-list":
			parts := strings.Split(val, ",")
			users := make([]map[string]string, 0, len(parts))
			for _, e := range parts {
				e = strings.TrimSpace(e)
				if e != "" {
					users = append(users, map[string]string{"email": e})
				}
			}
			body[mapping.FieldPath] = users
		default:
			body[mapping.FieldPath] = val
		}
	}

	if err := applyPromotedFlags(body, sh, cmd, bodySchema, false); err != nil {
		return nil, err
	}
	return encodeBody(body)
}

// applyPromotedFlags sets each promoted flag with a non-empty value on body,
// at its (possibly dotted) FieldPath. When onlyChanged is true (merging into
// --body), untouched flags are skipped so a flag's default cannot overwrite a
// field supplied in the JSON body.
func applyPromotedFlags(body map[string]interface{}, sh *BodyShorthand, cmd *cobra.Command, bodySchema *base.SchemaProxy, onlyChanged bool) error {
	// Stdin can be read once: refuse a second reader before reading anything.
	stdinFlag := ""
	for _, fm := range sh.Flags {
		if fm.Input == "" {
			continue
		}
		flag := cmd.Flags().Lookup(fm.FlagName)
		if flag == nil || (onlyChanged && !flag.Changed) {
			continue
		}
		if flag.Value.String() == "@-" {
			if stdinFlag != "" {
				return fmt.Errorf("--%s and --%s both read stdin; read one of them from a file instead", stdinFlag, fm.FlagName)
			}
			stdinFlag = fm.FlagName
		}
	}

	for _, fm := range sh.Flags {
		flag := cmd.Flags().Lookup(fm.FlagName)
		if flag == nil || (onlyChanged && !flag.Changed) {
			continue
		}
		val := flag.Value.String()
		if val == "" && !flag.Changed {
			continue
		}

		var v interface{}
		switch fm.Input {
		case inputText, inputJSON:
			data, source, err := readFlagInput(fm.FlagName, val)
			if err != nil {
				return err
			}
			if fm.Input == inputText {
				v = string(data)
				break
			}
			if !json.Valid(data) {
				if source == "" && looksLikePath(val) {
					return fmt.Errorf("--%s looks like a file path, not JSON: %s\nread the file instead: --%s %s",
						fm.FlagName, val, fm.FlagName, shellQuote("@"+val))
				}
				where := "--" + fm.FlagName
				if source != "" {
					where = source
				}
				return fmt.Errorf("--%s expects JSON; %s is not valid JSON: %s", fm.FlagName, where, jsonProblem(data))
			}
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.UseNumber()
			if err := dec.Decode(&v); err != nil {
				where := "--" + fm.FlagName
				if source != "" {
					where = source
				}
				return fmt.Errorf("--%s expects JSON; %s is not valid JSON: %s", fm.FlagName, where, jsonProblem(data))
			}
		default:
			fieldType, err := shorthandFieldType(bodySchema, fm.FieldPath)
			if err != nil {
				return fmt.Errorf("invalid shorthand --%s: %w", fm.FlagName, err)
			}
			if fieldType == "boolean" {
				parsed, err := strconv.ParseBool(val)
				if err != nil {
					return fmt.Errorf("invalid --%s value %q: expected a boolean", fm.FlagName, val)
				}
				v = parsed
			} else {
				v = val
			}
		}
		if err := setFieldPath(body, fm.FieldPath, v); err != nil {
			return fmt.Errorf("--%s: %w", fm.FlagName, err)
		}
	}
	return nil
}

// readFlagInput returns a text/JSON promoted flag's content: the file named by
// @path, stdin for @-, or the value itself. source describes where the bytes
// came from, or is empty for the literal value.
func readFlagInput(flagName, val string) ([]byte, string, error) {
	if !strings.HasPrefix(val, "@") {
		return []byte(val), "", nil
	}
	path := strings.TrimPrefix(val, "@")
	var (
		data   []byte
		source string
		err    error
	)
	switch {
	case path == "-":
		source = "stdin"
		data, err = readStdin()
		if err != nil {
			return nil, "", fmt.Errorf("--%s: reading stdin: %w", flagName, err)
		}
	case strings.TrimSpace(path) == "":
		return nil, "", fmt.Errorf("--%s: no file path after \"@\"; use --%s @path/to/file", flagName, flagName)
	default:
		path = expandHome(path)
		source = "file " + path
		data, err = readBodyFile(path)
		if err != nil {
			return nil, "", fmt.Errorf("--%s: %w", flagName, err)
		}
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, "", fmt.Errorf("--%s: nothing read from %s", flagName, source)
	}
	return data, source, nil
}

// setFieldPath sets v at a dotted path in body, creating intermediate objects.
func setFieldPath(body map[string]interface{}, path string, v interface{}) error {
	segs := strings.Split(path, ".")
	cur := body
	for i, seg := range segs[:len(segs)-1] {
		next, ok := cur[seg]
		if !ok || next == nil {
			m := map[string]interface{}{}
			cur[seg] = m
			cur = m
			continue
		}
		m, ok := next.(map[string]interface{})
		if !ok {
			return fmt.Errorf("cannot set %q: %q in the body is not an object", path, strings.Join(segs[:i+1], "."))
		}
		cur = m
	}
	cur[segs[len(segs)-1]] = v
	return nil
}

// encodeBody serializes an assembled body. HTML escaping is off so markup in
// a field (an app's HTML) isn't inflated with \u003c-style escapes, which
// would count against the server's size caps.
func encodeBody(body map[string]interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// shorthandFieldType resolves a promoted flag against the operation's request
// body schema. The shorthand registry chooses which fields get a convenient
// CLI flag; the OpenAPI document remains authoritative for their JSON types.
func shorthandFieldType(bodySchema *base.SchemaProxy, fieldPath string) (string, error) {
	if bodySchema == nil {
		return "string", nil
	}
	fieldSchema, err := resolveField(bodySchema, fieldPath, "field")
	if err != nil {
		return "", fmt.Errorf("field %q is not present in the request schema: %w", fieldPath, err)
	}
	return schemaType(fieldSchema), nil
}
