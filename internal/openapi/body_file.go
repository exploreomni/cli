package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/pb33f/libopenapi/datamodel/high/base"
)

// bodyFileFlagName injects a file's raw text as a JSON-escaped string into a
// request body field, so callers never have to hand-escape HTML, YAML, SQL, or
// Markdown into --body.
const bodyFileFlagName = "body-file"

// bodyUsesStdin reports whether a raw --body/--json-body flag value reads stdin.
func bodyUsesStdin(raw string) bool {
	return raw == "-" || raw == "@-"
}

// applyBodyFiles merges one or more `--body-file path=file` entries into a JSON
// request body. Each file's raw UTF-8 contents are set as a JSON string at the
// dotted field path, creating intermediate objects as needed.
//
// When entries is empty, body is returned untouched so callers that don't use
// --body-file keep exact byte-for-byte --body passthrough.
func applyBodyFiles(entries []string, body []byte, stdinUsed bool, op *operationInfo) ([]byte, error) {
	if len(entries) == 0 {
		return body, nil
	}

	root := map[string]any{}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&root); err != nil {
			return nil, fmt.Errorf("--%s requires a JSON object request body: %w", bodyFileFlagName, err)
		}
		if root == nil {
			return nil, fmt.Errorf("--%s requires a JSON object request body", bodyFileFlagName)
		}
	}

	for _, entry := range entries {
		fieldPath, filePath, ok := strings.Cut(entry, "=")
		fieldPath = strings.TrimSpace(fieldPath)
		if !ok || fieldPath == "" || strings.TrimSpace(filePath) == "" {
			return nil, fmt.Errorf("--%s expects field=path (e.g. --%s html=app.html or --%s html=- for stdin), got %q",
				bodyFileFlagName, bodyFileFlagName, bodyFileFlagName, entry)
		}

		segs, err := splitBodyFilePath(fieldPath)
		if err != nil {
			return nil, err
		}

		if err := checkTopLevelBodyField(op, segs[0]); err != nil {
			return nil, err
		}

		var data []byte
		if filePath == "-" {
			if stdinUsed {
				return nil, fmt.Errorf("stdin (\"-\") can only be read once; pass one input via a file instead")
			}
			stdinUsed = true
			data, err = readStdin()
			if err != nil {
				return nil, fmt.Errorf("reading stdin for --%s %s: %w", bodyFileFlagName, fieldPath, err)
			}
		} else {
			resolvedPath := expandHome(filePath)
			data, err = readBodyFile(resolvedPath)
			if err != nil {
				// Callers used to `--body @file` sometimes write `--body-file html=@app.html`.
				// Don't silently strip "@" (a file can be named @foo), but offer a direct hint
				// when the stripped path actually exists.
				if strings.HasPrefix(filePath, "@") && os.IsNotExist(unwrapPathError(err, resolvedPath)) {
					trimmed := strings.TrimPrefix(filePath, "@")
					if info, statErr := os.Stat(expandHome(trimmed)); statErr == nil && !info.IsDir() {
						return nil, fmt.Errorf("%w\ndrop the leading \"@\" with --%s: --%s %s=%s",
							err, bodyFileFlagName, bodyFileFlagName, fieldPath, shellQuote(trimmed))
					}
				}
				return nil, err
			}
		}

		if err := setJSONFieldPath(root, segs, string(data)); err != nil {
			return nil, err
		}
	}

	return marshalJSONBody(root)
}

func splitBodyFilePath(fieldPath string) ([]string, error) {
	rawSegs := strings.Split(fieldPath, ".")
	segs := make([]string, len(rawSegs))
	for i, s := range rawSegs {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, fmt.Errorf("--%s %q has an empty path segment", bodyFileFlagName, fieldPath)
		}
		segs[i] = s
	}
	return segs, nil
}

// checkTopLevelBodyField rejects mistyped top-level fields before any network
// call when the operation's request body schema declares a closed set of
// properties. Schemas with open additionalProperties pass through untouched.
func checkTopLevelBodyField(op *operationInfo, prop string) error {
	if op == nil || op.BodySchema == nil {
		return nil
	}
	schema := op.BodySchema.Schema()
	if schema == nil || schemaAllowsOpenAdditionalProps(schema) {
		return nil
	}
	declared := bodyProperties(op)
	if len(declared) == 0 {
		return nil
	}
	for _, p := range declared {
		if p == prop {
			return nil
		}
	}
	return fmt.Errorf("--%s: unknown body field %q (available: %s)", bodyFileFlagName, prop, strings.Join(declared, ", "))
}

func schemaAllowsOpenAdditionalProps(s *base.Schema) bool {
	if s == nil || s.AdditionalProperties == nil {
		return false
	}
	// AdditionalProperties is either a sub-schema (IsA) or a boolean (IsB).
	return s.AdditionalProperties.IsA() || (s.AdditionalProperties.IsB() && s.AdditionalProperties.B)
}

func setJSONFieldPath(root map[string]any, segs []string, value string) error {
	cur := root
	for i := 0; i < len(segs)-1; i++ {
		seg := segs[i]
		existing, exists := cur[seg]
		if !exists || existing == nil {
			next := map[string]any{}
			cur[seg] = next
			cur = next
			continue
		}
		next, ok := existing.(map[string]any)
		if !ok {
			return fmt.Errorf("--%s %q: %q is not a JSON object",
				bodyFileFlagName, strings.Join(segs, "."), strings.Join(segs[:i+1], "."))
		}
		cur = next
	}
	cur[segs[len(segs)-1]] = value
	return nil
}

// marshalJSONBody encodes v without escaping '<', '>', or '&' as \uXXXX, keeping
// embedded HTML/SQL compact and readable (important for endpoints with tight byte caps).
func marshalJSONBody(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encoding request body: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func unwrapPathError(err error, path string) error {
	if err != nil && strings.Contains(err.Error(), "body file not found:") {
		if _, statErr := os.Stat(path); statErr != nil {
			return statErr
		}
	}
	return err
}
