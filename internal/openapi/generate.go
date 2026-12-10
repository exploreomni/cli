// Package openapi reads an OpenAPI 3.x spec and generates cobra commands
// for every operation. Path params become positional args, query params
// become flags, and request bodies are read from stdin or flags.
package openapi

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/pb33f/libopenapi"
	"github.com/pb33f/libopenapi/datamodel/high/base"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
	"github.com/pb33f/libopenapi/orderedmap"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// APIRequest is passed to the executor callback when a generated command runs.
type APIRequest struct {
	Cmd         *cobra.Command
	Method      string
	Path        string // fully resolved path with query string
	Body        []byte // nil for GET/DELETE
	ContentType string // request body media type; defaults to application/json when empty
}

// Executor is the callback that actually makes the HTTP request.
type Executor func(req APIRequest) error

// GenerateCommands parses an OpenAPI spec and returns cobra commands grouped by tag.
func GenerateCommands(specData []byte, exec Executor) ([]*cobra.Command, error) {
	doc, err := libopenapi.NewDocument(specData)
	if err != nil {
		return nil, fmt.Errorf("parsing openapi spec: %w", err)
	}

	model, err := doc.BuildV3Model()
	if err != nil {
		return nil, fmt.Errorf("building openapi model: %w", err)
	}

	// Group operations by tag → subcommand groups
	groups := map[string][]*operationInfo{}

	if model.Model.Paths != nil && model.Model.Paths.PathItems != nil {
		for pair := model.Model.Paths.PathItems.First(); pair != nil; pair = pair.Next() {
			pathStr := pair.Key()
			pathItem := pair.Value()
			extractOperations(pathStr, pathItem, groups)
		}
	}

	// Build cobra commands: one parent per tag, one child per operation
	var cmds []*cobra.Command
	tagNames := sortedKeys(groups)

	for _, tag := range tagNames {
		ops := groups[tag]
		tagCmd := NewGroupCommand(slugify(tag), fmt.Sprintf("%s commands", tag))

		for _, op := range ops {
			if err := validateFlagNames(op); err != nil {
				return nil, fmt.Errorf("generating command %q: %w", slugify(tag)+" "+commandName(op), err)
			}
			tagCmd.AddCommand(buildCommand(op, exec))
		}

		cmds = append(cmds, tagCmd)
	}

	return cmds, nil
}

const (
	// groupAnnotation marks a command as a subcommand group, so the shared
	// help func knows which commands to apply unknown-subcommand handling to.
	groupAnnotation = "omni/group"

	// unknownSubcommandAnnotation records that a command printed an
	// unknown-subcommand error instead of help. Cobra's help path always
	// returns nil from Execute, so the caller has to read this to exit
	// non-zero — see UnknownSubcommand.
	unknownSubcommandAnnotation = "omni/unknown-subcommand"
)

// NewGroupCommand builds a command that only groups subcommands (e.g. `omni
// models`), with the handling that keeps a mistyped or missing subcommand from
// looking like success: an unknown subcommand is a cobra-style error with
// suggestions, and a bare group prints its help to stderr — both exit non-zero
// with nothing on stdout. That covers `omni models list-branches --help`, which
// is a typo rather than a help request; plain `omni <group> --help` is
// unaffected (help on stdout, exit 0).
func NewGroupCommand(use, short string) *cobra.Command {
	cmd := &cobra.Command{
		Use:         use,
		Short:       short,
		Annotations: map[string]string{groupAnnotation: "true"},
		RunE:        GroupRunE,
	}
	cmd.SetHelpFunc(groupHelpFunc)
	return cmd
}

// GroupRunE is the RunE for a command built by NewGroupCommand.
func GroupRunE(cmd *cobra.Command, args []string) error {
	// Past flag parsing: from here on, errors are runtime errors, not usage
	// errors, so don't bury the message under the usage block.
	cmd.SilenceUsage = true

	if len(args) == 0 {
		// The group produced no data, so its help goes to stderr and stdout
		// stays empty for the pipe. The help text is the whole error report:
		// letting cobra append its own "Error: ..." line would state the same
		// failure twice, so silence it and let the non-zero exit speak.
		renderHelp(cmd.ErrOrStderr(), cmd)
		cmd.SilenceErrors = true
		return fmt.Errorf("%q requires a subcommand", cmd.CommandPath())
	}

	return errors.New(unknownSubcommandMessage(cmd, args[0]))
}

// groupHelpFunc backs --help for group commands and, by inheritance, for their
// subcommands. It only diverges from cobra's default when a group is asked for
// help with an unresolved positional argument left over — `omni models
// list-branches --help` — which is a typo, not a help request.
func groupHelpFunc(cmd *cobra.Command, _ []string) {
	leftover := cmd.Flags().Args()
	if !isGroup(cmd) || len(leftover) == 0 {
		renderHelp(cmd.OutOrStdout(), cmd)
		return
	}

	cmd.Annotations[unknownSubcommandAnnotation] = leftover[0]
	fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", cmd.ErrPrefix(), unknownSubcommandMessage(cmd, leftover[0]))
}

// UnknownSubcommand reports whether cmd's help output was really an
// unknown-subcommand error. Cobra returns a nil error from Execute whenever it
// handles the help flag, so main has to ask before choosing an exit code.
func UnknownSubcommand(cmd *cobra.Command) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd.Annotations[unknownSubcommandAnnotation]
	return ok
}

func isGroup(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Annotations[groupAnnotation] == "true"
}

func unknownSubcommandMessage(cmd *cobra.Command, typed string) string {
	var msg strings.Builder
	fmt.Fprintf(&msg, "unknown subcommand %q for %q", typed, cmd.CommandPath())
	if names := subcommandSuggestions(cmd, typed); len(names) > 0 {
		msg.WriteString("\n\nDid you mean this?")
		for _, n := range names {
			fmt.Fprintf(&msg, "\n\t%s", n)
		}
	}
	fmt.Fprintf(&msg, "\n\nRun '%s --help' for a list of available subcommands", cmd.CommandPath())
	return msg.String()
}

// renderHelp writes cobra's stock help text for cmd to w. It mirrors cobra's
// defaultHelpFunc rather than calling cmd.Help(), which dispatches back through
// HelpFunc — i.e. straight back into groupHelpFunc, forever.
func renderHelp(w io.Writer, cmd *cobra.Command) {
	desc := cmd.Long
	if desc == "" {
		desc = cmd.Short
	}
	if desc = strings.TrimRight(desc, " \t\n"); desc != "" {
		fmt.Fprintf(w, "%s\n\n", desc)
	}
	if cmd.Runnable() || cmd.HasSubCommands() {
		fmt.Fprint(w, cmd.UsageString())
	}
}

// subcommandSuggestions returns close matches for a mistyped subcommand. It
// extends cobra's Levenshtein/prefix matching with a reverse-prefix pass so an
// over-specified guess like `models list-branches` still points at `list`
// (the real answer being `list --model-kind BRANCH`).
func subcommandSuggestions(cmd *cobra.Command, typed string) []string {
	if cmd.DisableSuggestions {
		return nil
	}
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}

	seen := map[string]bool{}
	var names []string
	for _, s := range cmd.SuggestionsFor(typed) {
		if !seen[s] {
			seen[s] = true
			names = append(names, s)
		}
	}
	for _, sub := range cmd.Commands() {
		if !sub.IsAvailableCommand() || seen[sub.Name()] {
			continue
		}
		if strings.HasPrefix(strings.ToLower(typed), strings.ToLower(sub.Name())+"-") {
			seen[sub.Name()] = true
			names = append(names, sub.Name())
		}
	}
	return names
}

type paramInfo struct {
	Name        string
	In          string // path, query, header
	Description string
	Required    bool
	Type        string // string, integer, boolean, number
	Enum        []string
}

type operationInfo struct {
	Tag           string
	OperationID   string
	Summary       string
	Description   string
	Method        string
	Path          string
	PathParams    []paramInfo
	QueryParams   []paramInfo
	HasBody       bool
	BodySchema    *base.SchemaProxy // request body schema, when HasBody
	BodyMediaType string
	BodyFields    []multipartFieldInfo
	Response      *responseInfo // success (2xx) response, when the spec declares one
	Deprecated    bool
}

// responseInfo captures the operation's success response so --schema can show
// callers what shape comes back — otherwise invisible without making a call.
type responseInfo struct {
	Status      string
	ContentType string
	Description string
	Schema      *base.SchemaProxy // nil when the status declares no body/schema
	Streams     bool              // a text/ndjson query stream is among the declared media types
}

func extractOperations(pathStr string, item *v3.PathItem, groups map[string][]*operationInfo) {
	methods := map[string]*v3.Operation{
		"GET":    item.Get,
		"POST":   item.Post,
		"PUT":    item.Put,
		"DELETE": item.Delete,
		"PATCH":  item.Patch,
	}

	for method, op := range methods {
		if op == nil {
			continue
		}

		tag := "misc"
		if len(op.Tags) > 0 {
			tag = op.Tags[0]
		}

		info := &operationInfo{
			Tag:         tag,
			OperationID: op.OperationId,
			Summary:     op.Summary,
			Description: op.Description,
			Method:      method,
			Path:        pathStr,
			Deprecated:  boolVal(op.Deprecated),
		}

		// Collect parameters
		for _, p := range op.Parameters {
			pi := paramInfo{
				Name:        p.Name,
				In:          p.In,
				Description: p.Description,
				Required:    boolVal(p.Required),
				Type:        schemaType(p.Schema),
			}
			if p.Schema != nil && p.Schema.Schema() != nil {
				s := p.Schema.Schema()
				enums := s.Enum
				if len(enums) == 0 && pi.Type == "array" && s.Items != nil && s.Items.IsA() && s.Items.A != nil && s.Items.A.Schema() != nil {
					enums = s.Items.A.Schema().Enum
				}
				for _, e := range enums {
					if e != nil {
						pi.Enum = append(pi.Enum, fmt.Sprintf("%v", e.Value))
					}
				}
			}
			switch p.In {
			case "path":
				info.PathParams = append(info.PathParams, pi)
			case "query":
				info.QueryParams = append(info.QueryParams, pi)
			}
		}

		// Positional args follow the URL shape, not the spec's parameters
		// array — some endpoints declare path params out of path order.
		sort.SliceStable(info.PathParams, func(i, j int) bool {
			return strings.Index(pathStr, "{"+info.PathParams[i].Name+"}") <
				strings.Index(pathStr, "{"+info.PathParams[j].Name+"}")
		})

		// Check for request body
		if op.RequestBody != nil {
			info.HasBody = true
			mediaType, media := requestBodyMediaType(op.RequestBody)
			info.BodyMediaType = mediaType
			if media != nil {
				info.BodySchema = media.Schema
			}
			if mp := multipartMediaType(op.RequestBody); mp != nil {
				info.BodyFields = multipartFields(mp.Schema, mp.Encoding)
			}
		}

		info.Response = successResponse(op.Responses)

		groups[tag] = append(groups[tag], info)
	}
}

func buildCommand(op *operationInfo, exec Executor) *cobra.Command {
	// Build the use string: operation-name <path-param1> <path-param2> ...
	name := commandName(op)
	queryFlags := resolveQueryFlags(op)
	use := name
	for _, p := range op.PathParams {
		use += " <" + canonicalName(p.Name) + ">"
	}

	short := op.Summary
	if short == "" {
		short = fmt.Sprintf("%s %s", op.Method, op.Path)
	}

	long := op.Description
	if op.Deprecated {
		long = "DEPRECATED: " + long
	}

	annotations := map[string]string{}
	if props := bodyProperties(op); len(props) > 0 {
		annotations[BodyPropsAnnotation] = strings.Join(props, ",")
	}
	if op.Response != nil && op.Response.Streams {
		annotations[StreamAnnotation] = "true"
	}

	cmd := &cobra.Command{
		Use:         use,
		Short:       short,
		Long:        long,
		Deprecated:  deprecatedMsg(op),
		Annotations: annotations,
		Args:        cobra.ExactArgs(len(op.PathParams)),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Flags parsed and args validated: anything that fails from here on
			// (bad body, HTTP 4xx/5xx) is a runtime error, and dumping the usage
			// block after it just buries the message — and, when the caller is
			// piping, mixes prose into the stream.
			cmd.SilenceUsage = true

			// Substitute path params
			path := op.Path
			for i, p := range op.PathParams {
				path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(args[i]), 1)
			}

			// Build query string from flags.
			//
			// The flag name is the canonical kebab-case rendering of the param
			// (branchId → --branch-id), but the query string must use the
			// param's ORIGINAL spec spelling — the server rejects "branch-id"
			// where it expects "branchId", so the two must not be conflated.
			// That holds for renamed params too: --param-base-url still goes
			// out as baseUrl=.
			//
			// A param goes out when its flag was typed, not when its value is
			// non-empty: an explicit `--sections ""` is a request for
			// `?sections=`, which the server can treat differently from the
			// param being absent. checkRequiredQueryParams still refuses an
			// empty value for a required param.
			query := url.Values{}
			for _, qf := range queryFlags {
				if !cmd.Flags().Changed(qf.Name) {
					continue
				}
				if qf.Param.Type == "array" {
					vals, err := cmd.Flags().GetStringArray(qf.Name)
					if err != nil {
						return err
					}
					for _, val := range vals {
						query.Add(qf.Param.Name, val)
					}
					continue
				}
				val, err := cmd.Flags().GetString(qf.Name)
				if err != nil {
					return err
				}
				query.Set(qf.Param.Name, val)
			}
			if err := applyExtraQueryParams(cmd, queryFlags, query); err != nil {
				return err
			}
			if err := checkRequiredQueryParams(queryFlags, query); err != nil {
				return err
			}
			if len(query) > 0 {
				path += "?" + query.Encode()
			}

			// Read body from stdin, a file, or the flag value itself.
			var body []byte
			contentType := op.BodyMediaType
			if op.HasBody {
				// Flag selection goes by Changed, not by value: an explicitly
				// empty --body is a mistake worth reporting rather than an
				// unset flag.
				if cmd.Flags().Changed("body") && cmd.Flags().Changed("json-body") {
					return fmt.Errorf("cannot use both --body and --json-body; use one or the other")
				}

				flagName := "body"
				if cmd.Flags().Changed("json-body") {
					flagName = "json-body"
				}

				bodyProvided := cmd.Flags().Changed(flagName)
				if bodyProvided {
					raw, _ := cmd.Flags().GetString(flagName)
					var err error
					body, err = resolveBody(raw, flagName)
					if err != nil {
						// A body input error is self-explanatory; the usage
						// block would bury the hint.
						cmd.SilenceUsage = true
						return err
					}
				}

				if op.BodyMediaType == "multipart/form-data" {
					var err error
					body, contentType, err = buildMultipartBody(cmd, body, bodyProvided, op.BodyFields)
					if err != nil {
						return err
					}
				} else if len(op.BodyFields) > 0 {
					// Dual JSON + multipart endpoint: keep --body as
					// application/json, and switch to multipart/form-data when
					// the caller uses any multipart flag (--file, etc.).
					changedMultipart := changedMultipartFlags(cmd, op.BodyFields)
					if len(changedMultipart) > 0 {
						if bodyProvided {
							return fmt.Errorf("cannot combine --%s with multipart flags (%s); pass all fields as multipart flags or send a JSON body via --%s", flagName, strings.Join(changedMultipart, ", "), flagName)
						}
						var err error
						body, contentType, err = buildMultipartBody(cmd, nil, false, op.BodyFields)
						if err != nil {
							return err
						}
					}
				}
			}

			return exec(APIRequest{
				Cmd:         cmd,
				Method:      op.Method,
				Path:        path,
				Body:        body,
				ContentType: contentType,
			})
		},
	}

	// Accept any spelling of a registered flag that differs only in case or
	// dash/underscore placement, so --branchid and --branchId both hit the
	// canonical --branch-id no matter how the spec spelled the param.
	cmd.Flags().SetNormalizeFunc(NormalizeFlagName)

	// Register query params as flags. Params the spec marks required are marked
	// required on the flag too, so a missing one fails here instead of costing a
	// round trip and a server 400.
	hasRequiredQuery := false
	for _, qf := range queryFlags {
		desc := qf.Param.Description
		if len(qf.Param.Enum) > 0 {
			desc += fmt.Sprintf(" [%s]", strings.Join(qf.Param.Enum, ", "))
		}
		if qf.Note != "" {
			// Say so in --help, otherwise the flag looks like a typo next to
			// the spec's parameter name.
			desc = strings.TrimSpace(desc)
			if desc != "" {
				desc += " "
			}
			desc += qf.Note
		}
		if qf.Param.Type == "array" {
			desc = strings.TrimSpace(desc + " (repeatable)")
		}
		if qf.Param.Required {
			desc = strings.TrimSpace(desc + " (required)")
		}
		if qf.Param.Type == "array" {
			cmd.Flags().StringArray(qf.Name, nil, flagUsage(desc))
		} else {
			cmd.Flags().String(qf.Name, "", flagUsage(desc))
		}
		if qf.Param.Required {
			cmd.MarkFlagRequired(qf.Name)
			hasRequiredQuery = true
		}
	}

	// If the operation accepts a body, add --body and --json-body flags.
	if op.HasBody {
		bodyHelp := `request body as JSON string, "@path/to/file.json" to read a file, or "-" for stdin (run with --schema to see its shape)`
		switch {
		case op.BodyMediaType == "multipart/form-data":
			bodyHelp = `multipart fields as JSON string, "@path/to/file.json", or "-" for stdin; binary field values are file paths`
		case len(op.BodyFields) > 0:
			bodyHelp = `request body as JSON string, "@path/to/file.json", or "-" for stdin (run with --schema to see its shape); or use the multipart flags to upload files directly`
		}
		cmd.Flags().String("body", "", bodyHelp)
		cmd.Flags().String("json-body", "", `request body as JSON string, "@path/to/file.json", or "-" for stdin (alias for --body)`)
		cmd.Flags().MarkHidden("json-body")

		if len(op.BodyFields) > 0 {
			registerMultipartFlags(cmd, op.BodyFields)
		}
	}

	// Apply body shorthand if one exists for this operation
	sh := GetBodyShorthand(op.OperationID)
	if sh != nil {
		applyBodyShorthand(cmd, op, sh)
	}

	// Escape hatch for query params the spec doesn't declare: without it, an
	// operation whose server requires an undeclared param is simply uncallable.
	// Registered after every other flag and guarded so a spec param or shorthand
	// flag that resolves to "query" keeps its own name instead of panicking the
	// flag registration.
	if cmd.Flags().Lookup(queryFlagName) == nil {
		cmd.Flags().StringArray(queryFlagName, nil, "send an extra query parameter not declared in the spec (repeatable, key=value)")
	}

	// Describe the positional args in the long help. Cobra's usage line only
	// shows the placeholders, so without this the spec's param descriptions
	// (e.g. "branch name", not "branch UUID") never reach the reader.
	if args := argumentsHelp(op, sh); args != "" {
		if cmd.Long == "" {
			cmd.Long = short
		}
		cmd.Long = strings.TrimRight(cmd.Long, "\n") + "\n\n" + args
	}

	// Add the --schema discovery flag last, after any shorthand has replaced
	// Args/RunE, so the short-circuit wraps the final versions. Registered for
	// every operation — bodyless ones still describe their args, query flags and
	// response shape.
	names := RegisterSchemaFlag(cmd, func(c *cobra.Command, names SchemaFlags) error {
		return emitBodySchema(c, op, names)
	})

	// Required query flags must not block --schema: it's pure local discovery
	// with no API call, so it needs no params at all. Cobra runs PreRunE before
	// ValidateRequiredFlags, so toggling the annotation here is enough. It's
	// rewritten on every invocation (not just cleared) so a --schema run can't
	// leave the requirement relaxed for a later one.
	if hasRequiredQuery {
		cmd.PreRunE = func(c *cobra.Command, args []string) error {
			required := "true"
			if schemaRequested(c, names.Schema) {
				required = "false"
			}
			for _, qf := range queryFlags {
				if !qf.Param.Required {
					continue
				}
				if err := c.Flags().SetAnnotation(qf.Name, cobra.BashCompOneRequiredFlag, []string{required}); err != nil {
					return err
				}
			}
			return nil
		}
	}

	return cmd
}

// argumentsHelp renders an "Arguments:" block listing every positional the
// command accepts — path params first (in URL order), then any body-shorthand
// args — with the description the spec gives for each. Returns "" when the
// command takes no positionals.
func argumentsHelp(op *operationInfo, sh *BodyShorthand) string {
	type argLine struct{ name, desc string }
	var lines []argLine

	for _, p := range op.PathParams {
		// canonicalName, not slugify: the usage line spells positionals the
		// canonical way ("<model-id>"), and a differently-spelled name here
		// reads as a second, unrelated argument.
		lines = append(lines, argLine{"<" + canonicalName(p.Name) + ">", firstLine(p.Description)})
	}
	if sh != nil {
		for _, a := range sh.Args {
			lines = append(lines, argLine{"<" + a.Name + ">", firstLine(a.Description)})
		}
	}
	if len(lines) == 0 {
		return ""
	}

	width := 0
	for _, l := range lines {
		if len(l.name) > width {
			width = len(l.name)
		}
	}

	var b strings.Builder
	b.WriteString("Arguments:")
	for _, l := range lines {
		b.WriteString("\n  " + l.name)
		if l.desc != "" {
			b.WriteString(strings.Repeat(" ", width-len(l.name)) + "  " + l.desc)
		}
	}
	return b.String()
}

// firstLine keeps the Arguments block to one line per arg.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// flagUsage quotes a description's `code` spans with ' instead: pflag reads the
// first backquoted word in a flag's usage as its value placeholder, so a spec
// description mentioning `job_ids` would print as --job-ids job_ids.
func flagUsage(desc string) string {
	return strings.ReplaceAll(desc, "`", "'")
}

// queryFlagName is the generic escape hatch flag for query params the spec
// doesn't declare.
const queryFlagName = "query"

// applyExtraQueryParams merges repeatable --query key=value pairs into the
// query string. Keys are sent verbatim — the server sees exactly what the user
// typed. A key that also has an explicitly-set declared flag is ambiguous and
// errors rather than silently picking one; repeating the same key is allowed
// and sends every value (some params are arrays).
func applyExtraQueryParams(cmd *cobra.Command, queryFlags []queryFlag, query url.Values) error {
	extras, err := cmd.Flags().GetStringArray(queryFlagName)
	if err != nil {
		// The flag isn't registered — a spec param claimed the name.
		return nil
	}
	for _, kv := range extras {
		key, val, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			return fmt.Errorf("invalid --query value %q: expected key=value", kv)
		}
		for _, qf := range queryFlags {
			// Match the way flags themselves match: any spelling differing only
			// in case or dash/underscore placement is the same parameter, under
			// either the spec's name or the flag it was registered as.
			if flagLookupKey(key) != flagLookupKey(qf.Param.Name) && flagLookupKey(key) != flagLookupKey(qf.Name) {
				continue
			}
			if cmd.Flags().Changed(qf.Name) {
				return fmt.Errorf("--query %s=... conflicts with --%s; set that parameter one way or the other", key, qf.Name)
			}
		}
		query.Add(key, val)
	}
	return nil
}

// checkRequiredQueryParams verifies every spec-required query param ended up in
// the query string with a non-empty value. MarkFlagRequired only proves the flag
// was supplied, so `--q=` (or `--query q=`) would otherwise pass validation and
// then be dropped as empty — exactly the server 400 round trip this is meant to
// avoid. A value under either the spec spelling or the flag spelling counts,
// mirroring how --query conflicts are detected.
func checkRequiredQueryParams(queryFlags []queryFlag, query url.Values) error {
	// Index the assembled query by the same normalized key flags match on, so a
	// value that arrived through --query counts no matter which spelling of the
	// param the user typed.
	byKey := map[string][]string{}
	for k, vals := range query {
		key := flagLookupKey(k)
		byKey[key] = append(byKey[key], vals...)
	}

	var missing []string
	for _, qf := range queryFlags {
		if !qf.Param.Required {
			continue
		}
		if hasNonEmptyValue(byKey[flagLookupKey(qf.Param.Name)]) || hasNonEmptyValue(byKey[flagLookupKey(qf.Name)]) {
			continue
		}
		missing = append(missing, `"`+qf.Name+`"`)
	}
	if len(missing) > 0 {
		return fmt.Errorf("required flag(s) %s cannot be empty", strings.Join(missing, ", "))
	}
	return nil
}

func hasNonEmptyValue(vals []string) bool {
	for _, v := range vals {
		if v != "" {
			return true
		}
	}
	return false
}

// schemaRequested reports whether the schema discovery flag — registered under
// name, which is not always "schema" (see RegisterSchemaFlag) — is set.
func schemaRequested(cmd *cobra.Command, name string) bool {
	v, err := cmd.Flags().GetBool(name)
	return err == nil && v
}

// BodyPropsAnnotation lists the top-level property names of a command's JSON
// request body, so callers outside this package can ask what a body accepts
// without re-parsing the spec. Read off the spec rather than hard-coded, so an
// endpoint growing a field is covered without a code change.
const BodyPropsAnnotation = "omni/body-props"

// StreamAnnotation marks a command whose success response is a query stream.
const StreamAnnotation = "omni/stream"

// ReturnsStream reports whether cmd's success response is a query stream.
func ReturnsStream(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Annotations[StreamAnnotation] == "true"
}

// BodyDeclares reports whether cmd's JSON request body has a top-level
// property called name.
func BodyDeclares(cmd *cobra.Command, name string) bool {
	if cmd == nil {
		return false
	}
	for _, p := range strings.Split(cmd.Annotations[BodyPropsAnnotation], ",") {
		if p == name {
			return true
		}
	}
	return false
}

func bodyProperties(op *operationInfo) []string {
	if op.BodySchema == nil || op.BodyMediaType != "application/json" {
		return nil
	}
	schema := op.BodySchema.Schema()
	if schema == nil {
		return nil
	}
	_, props := gatherObject(schema, nil)
	for k, v := range unionProps(schema, nil) {
		props[k] = v
	}
	return sortedKeys(props)
}

// requestBodyMediaType returns the media type and definition the CLI will use,
// preferring application/json for backward compatibility and otherwise using
// the first declared media type. Entries with no schema are skipped, so a
// schema-less application/json stub never shadows a real multipart definition.
func requestBodyMediaType(rb *v3.RequestBody) (string, *v3.MediaType) {
	if rb == nil || rb.Content == nil {
		return "", nil
	}
	var firstType string
	var first *v3.MediaType
	for pair := rb.Content.First(); pair != nil; pair = pair.Next() {
		mt := pair.Value()
		if mt == nil || mt.Schema == nil {
			continue
		}
		if pair.Key() == "application/json" {
			return pair.Key(), mt
		}
		if first == nil {
			firstType = pair.Key()
			first = mt
		}
	}
	return firstType, first
}

// multipartMediaType returns the multipart/form-data media type definition
// when the request body declares one with a schema, even if application/json
// is also declared.
func multipartMediaType(rb *v3.RequestBody) *v3.MediaType {
	if rb == nil || rb.Content == nil {
		return nil
	}
	mt, ok := rb.Content.Get("multipart/form-data")
	if !ok || mt == nil || mt.Schema == nil {
		return nil
	}
	return mt
}

// bodyFlagIsJSON reports whether the --body flag value is JSON, and so worth
// validating client-side. A JSON body is sent verbatim; a multipart body takes
// a JSON object of field values that buildMultipartBody turns into form parts.
// A body with no declared content defaults to JSON — that's what the CLI sends.
// Any other media type passes --body through as raw bytes, unvalidated.
func (op *operationInfo) bodyFlagIsJSON() bool {
	switch {
	case op.BodyMediaType == "", op.BodyMediaType == "application/json":
		return true
	case op.BodyMediaType == "multipart/form-data":
		return true
	}
	return strings.HasSuffix(op.BodyMediaType, "+json")
}

// successResponse returns the operation's success response: the lowest declared
// 2xx status (the happy path; a lower code wins so 200 beats a 202 fallback),
// falling back to an OpenAPI range key ("2XX") when only that is declared — a
// specific code always beats the wildcard. It returns nil when no success status
// is declared at all, and a schema-less responseInfo when the status carries no
// body (e.g. 204).
func successResponse(resps *v3.Responses) *responseInfo {
	if resps == nil || resps.Codes == nil {
		return nil
	}

	best := 0
	var bestResp *v3.Response
	var bestCode string
	var wildcardResp *v3.Response
	var wildcardCode string

	for pair := resps.Codes.First(); pair != nil; pair = pair.Next() {
		key := pair.Key()
		if isSuccessRange(key) {
			if wildcardResp == nil {
				wildcardCode, wildcardResp = key, pair.Value()
			}
			continue
		}
		code, err := strconv.Atoi(key)
		if err != nil || code < 200 || code > 299 {
			continue
		}
		if bestResp == nil || code < best {
			best, bestCode, bestResp = code, key, pair.Value()
		}
	}
	if bestResp == nil {
		bestCode, bestResp = wildcardCode, wildcardResp
	}
	if bestResp == nil {
		return nil
	}

	info := &responseInfo{Status: bestCode, Description: bestResp.Description}
	info.ContentType, info.Schema = pickMediaType(bestResp.Content)
	if bestResp.Content != nil {
		for pair := bestResp.Content.First(); pair != nil; pair = pair.Next() {
			if strings.HasPrefix(pair.Key(), "text/ndjson") {
				info.Streams = true
			}
		}
	}
	return info
}

// isSuccessRange reports whether a response key is the OpenAPI 2xx range
// wildcard. The spec writes ranges uppercase ("2XX"), but tolerate any casing.
func isSuccessRange(key string) bool {
	return len(key) == 3 && key[0] == '2' && (key[1] == 'X' || key[1] == 'x') && (key[2] == 'X' || key[2] == 'x')
}

// pickMediaType chooses which declared media type to report, preferring
// application/json and then the first type carrying a schema. A media type that
// declares no schema is still reported by name with a nil schema: "this comes
// back as text/csv, shape undocumented" beats implying the response is empty.
func pickMediaType(content *orderedmap.Map[string, *v3.MediaType]) (string, *base.SchemaProxy) {
	if content == nil {
		return "", nil
	}

	var jsonType string
	var jsonSchema *base.SchemaProxy
	var firstWithSchema string
	var firstSchema *base.SchemaProxy
	var firstAny string

	for pair := content.First(); pair != nil; pair = pair.Next() {
		key := pair.Key()
		var schema *base.SchemaProxy
		if mt := pair.Value(); mt != nil {
			schema = mt.Schema
		}
		if key == "application/json" {
			if schema != nil {
				return key, schema
			}
			if jsonType == "" {
				jsonType, jsonSchema = key, schema
			}
		}
		if schema != nil && firstWithSchema == "" {
			firstWithSchema, firstSchema = key, schema
		}
		if firstAny == "" {
			firstAny = key
		}
	}

	switch {
	case firstWithSchema != "":
		return firstWithSchema, firstSchema
	case jsonType != "":
		return jsonType, jsonSchema
	default:
		return firstAny, nil
	}
}

// commandName derives a CLI subcommand name from the operationId or method+path.
// The tag is already the parent command, so its slug is dropped from the
// kebab-cased operationId: as a prefix ("ModelsList" under Models → "list") or,
// failing that, at its first whole-word occurrence elsewhere
// ("userCustomOrganizationRolesSet" under Custom Organization Roles →
// "user-set"). Matching is on whole dash-separated words, so "ai" never
// matches inside "conversation-detail", and a name that is only the tag
// ("whoami" under Whoami) is kept rather than emptied.
func commandName(op *operationInfo) string {
	if op.OperationID != "" {
		return stripTagWords(canonicalName(op.OperationID), slugify(op.Tag))
	}
	// Fallback: method + last path segment
	parts := strings.Split(strings.Trim(op.Path, "/"), "/")
	last := parts[len(parts)-1]
	if strings.HasPrefix(last, "{") {
		if len(parts) >= 2 {
			last = parts[len(parts)-2]
		}
	}
	return strings.ToLower(op.Method) + "-" + slugify(last)
}

// stripTagWords removes the first run of words in name (both kebab-case) that
// equals tag, unless that would leave nothing.
func stripTagWords(name, tag string) string {
	words := strings.Split(name, "-")
	tagWords := strings.Split(tag, "-")
	if tag == "" || len(tagWords) >= len(words) {
		return name
	}
	for i := 0; i+len(tagWords) <= len(words); i++ {
		if slices.Equal(words[i:i+len(tagWords)], tagWords) {
			return strings.Join(slices.Concat(words[:i], words[i+len(tagWords):]), "-")
		}
	}
	return name
}

// Helper functions

func slugify(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	return s
}

// canonicalName renders an OpenAPI identifier — a parameter name or an
// operationId — as the kebab-case spelling the CLI uses for flags and command
// names. The spec names the same concept inconsistently across sibling
// operations ("branchId" here, "branch_id" there), so camelCase is split into
// words before slugifying and both spellings land on one flag:
//
//	branchId    → branch-id
//	branch_id   → branch-id
//	baseModelId → base-model-id
//	ModelsList  → models-list
//
// Acronym runs stay intact ("modelURL" → "model-url", "URLPrefix" →
// "url-prefix"), including when pluralized ("apiURLs" → "api-urls").
func canonicalName(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) {
			prev := rs[i-1]
			switch {
			case !unicode.IsUpper(prev) && prev != '-' && prev != '_' && prev != ' ':
				// lower/digit → upper: a word boundary ("pageSize").
				b.WriteRune('-')
			case unicode.IsUpper(prev) && i+1 < len(rs) && unicode.IsLower(rs[i+1]) && !isPluralS(rs, i+1):
				// End of an acronym run ("URLPrefix" → "URL-Prefix"), unless the
				// lowercase letter is just the acronym's plural ("URLs").
				b.WriteRune('-')
			}
		}
		b.WriteRune(r)
	}
	return slugify(b.String())
}

// isPluralS reports whether rs[i] is a lone trailing "s" pluralizing the
// acronym before it, as in "URLs" or "IDsList" — as opposed to the start of a
// following word, as in "JSONString".
func isPluralS(rs []rune, i int) bool {
	return rs[i] == 's' && (i+1 == len(rs) || !unicode.IsLower(rs[i+1]))
}

// globalFlagKeys are the flag names a generated query-param flag must never
// claim, keyed by flagLookupKey: the root command's persistent flags (mirrored
// from addGlobalFlags in cmd/omni/main.go, kept in sync by
// TestGlobalFlagsAreReserved) plus the --help flag cobra adds everywhere.
//
// Shadowing one of these is not merely confusing, it is unsafe: pflag's
// AddFlagSet skips a persistent flag whose name is already taken locally, so a
// spec param named "baseUrl" would take the --base-url slot before the root's
// persistent flag merged in, and resolveConfig's GetString("base-url") would
// then read the query param's value — one value both filtering the request and
// choosing the host it is sent to.
var globalFlagKeys = map[string]string{
	// Root persistent flags.
	flagLookupKey("profile"):     "profile",
	flagLookupKey("token"):       "token",
	flagLookupKey("base-url"):    "base-url",
	flagLookupKey("compact"):     "compact",
	flagLookupKey("format"):      "format",
	flagLookupKey("chart"):       "chart",
	flagLookupKey("chart-value"): "chart-value",
	flagLookupKey("chart-rows"):  "chart-rows",
	flagLookupKey("workbook"):    "workbook",
	// Added by cobra on every command; must stay a bool.
	flagLookupKey("help"): "help",
}

// bodyFlagKeys are the flags buildCommand registers for itself, but only on
// operations that take a request body. They are therefore reserved only on
// those commands: a bodyless operation with a param named "field" keeps
// --field, since nothing else on that command wants it.
var bodyFlagKeys = map[string]string{
	flagLookupKey("body"):      "body",
	flagLookupKey("json-body"): "json-body",
	flagLookupKey("schema"):    "schema",
	flagLookupKey("field"):     "field",
	flagLookupKey("depth"):     "depth",
}

// IsReservedFlagName reports whether name — in any spelling, since matching
// ignores case and dash/underscore placement — is claimed by a global or
// built-in flag present on every command. Flags that only some commands
// register (--body and friends) are handled per-operation by reservedFlagsFor.
func IsReservedFlagName(name string) bool {
	_, ok := globalFlagKeys[flagLookupKey(name)]
	return ok
}

// reservedFlagsFor returns the flag names a generated command claims for
// itself, keyed by flagLookupKey and mapped to the phrase --help uses when a
// query param has to be renamed around one. Globals are reserved on every
// command, --body and friends only on body-taking operations, and body
// shorthands only on the operation they are written for.
func reservedFlagsFor(op *operationInfo) map[string]string {
	reserved := map[string]string{}
	for key, name := range globalFlagKeys {
		reserved[key] = fmt.Sprintf("--%s is a global CLI flag", name)
	}
	if op.HasBody {
		for key, name := range bodyFlagKeys {
			reserved[key] = fmt.Sprintf("--%s is a built-in flag", name)
		}
	}
	if sh := GetBodyShorthand(op.OperationID); sh != nil {
		for _, f := range sh.Flags {
			reserved[flagLookupKey(f.FlagName)] = fmt.Sprintf("--%s is a body shorthand flag", f.FlagName)
		}
	}
	return reserved
}

// queryFlag is a query param together with the flag name it is actually
// registered under and, when that is not the param's canonical name, the
// explanation buildCommand puts in --help.
type queryFlag struct {
	Param paramInfo
	Name  string
	Note  string
}

// resolveQueryFlags assigns every query param on an operation a flag name that
// is free: the canonical kebab-case name, "param-"-prefixed if the command
// already claims that name (a global flag, --body and friends, a body
// shorthand), then "-2", "-3"... if an earlier param on the same operation got
// there first.
//
// Renaming rather than failing generation is deliberate: the spec is synced
// from upstream and can introduce a colliding param at any time, and a hard
// failure here would take the entire CLI down — every command, not just the
// affected one.
func resolveQueryFlags(op *operationInfo) []queryFlag {
	reserved := reservedFlagsFor(op)
	claimed := map[string]bool{}
	for key := range reserved {
		claimed[key] = true
	}

	flags := make([]queryFlag, 0, len(op.QueryParams))
	for _, q := range op.QueryParams {
		canonical := canonicalName(q.Name)
		base, note := canonical, ""
		if reason, ok := reserved[flagLookupKey(canonical)]; ok {
			base = "param-" + canonical
			note = fmt.Sprintf("(query param %q; renamed because %s)", q.Name, reason)
		}

		name := base
		if claimed[flagLookupKey(name)] {
			if note == "" {
				note = fmt.Sprintf("(query param %q; renamed because another param on this command also becomes --%s)", q.Name, base)
			}
			for n := 2; claimed[flagLookupKey(name)]; n++ {
				name = fmt.Sprintf("%s-%d", base, n)
			}
		}

		claimed[flagLookupKey(name)] = true
		flags = append(flags, queryFlag{Param: q, Name: name, Note: note})
	}
	return flags
}

// flagLookupKey reduces a flag name to the form used for matching: lowercased,
// with dashes and underscores dropped. "branchId", "branch-id", "branch_id"
// and "branchid" all reduce to "branchid".
func flagLookupKey(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r == '-' || r == '_' {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// NormalizeFlagName is a pflag normalization function that resolves a flag name
// the user typed to whichever flag is registered under an equivalent spelling,
// ignoring case and dash/underscore placement, so --branchid, --branch_id and
// --branchId all find a registered --branch-id.
//
// Names with no registered match are returned unchanged, which matters at
// registration time: pflag rewrites Flag.Name to whatever this returns, so
// returning the raw lookup key would make --help advertise "--branchid".
func NormalizeFlagName(fs *pflag.FlagSet, name string) pflag.NormalizedName {
	key := flagLookupKey(name)
	match := ""
	fs.VisitAll(func(f *pflag.Flag) {
		if match == "" && flagLookupKey(f.Name) == key {
			match = f.Name
		}
	})
	if match != "" {
		return pflag.NormalizedName(match)
	}
	return pflag.NormalizedName(name)
}

// validateFlagNames reports a body-shorthand flag that cannot be registered:
// one colliding with another shorthand on the same operation, or with a global
// or built-in flag. Shorthands are hand-written in this repo, so that is a bug
// to fix here — query params come from the synced spec and are renamed around
// the shorthands by resolveQueryFlags instead.
func validateFlagNames(op *operationInfo) error {
	sh := GetBodyShorthand(op.OperationID)
	if sh == nil {
		return nil
	}

	claimed := map[string]string{} // lookup key → description of the claimant
	for key, display := range globalFlagKeys {
		claimed[key] = fmt.Sprintf("--%s (global or built-in flag)", display)
	}
	if op.HasBody {
		for key, display := range bodyFlagKeys {
			claimed[key] = fmt.Sprintf("--%s (built-in flag)", display)
		}
	}

	for _, f := range sh.Flags {
		key := flagLookupKey(f.FlagName)
		desc := fmt.Sprintf("--%s (body shorthand for %s)", f.FlagName, op.OperationID)
		if prev, ok := claimed[key]; ok {
			return fmt.Errorf("%s collides with %s: flag names are matched ignoring case, dashes and underscores, so both resolve to %q", desc, prev, key)
		}
		claimed[key] = desc
	}

	return nil
}

func schemaType(proxy *base.SchemaProxy) string {
	if proxy == nil {
		return "string"
	}
	s := proxy.Schema()
	if s == nil {
		return "string"
	}
	if len(s.Type) > 0 {
		return s.Type[0]
	}
	return "string"
}

func boolVal(b *bool) bool {
	if b == nil {
		return false
	}
	return *b
}

func deprecatedMsg(op *operationInfo) string {
	if op.Deprecated {
		return "this operation is deprecated"
	}
	return ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

const maxStdinSize = 10 << 20 // 10 MB

func readStdin() ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(os.Stdin, maxStdinSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxStdinSize {
		return nil, fmt.Errorf("stdin input exceeds maximum size of 10 MB")
	}
	return data, nil
}
