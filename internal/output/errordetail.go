package output

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ErrorDetail pulls a readable message out of a JSON error body, given
// the same body as raw JSON, or nil when it is not JSON. It falls back to the raw body,
// or to an HTTP status string when the body is empty or carries no message.
func ErrorDetail(body json.RawMessage, raw []byte, status int) string {
	if body != nil {
		var obj map[string]any
		if err := json.Unmarshal(body, &obj); err == nil {
			for _, key := range []string{"detail", "message", "error"} {
				switch v := obj[key].(type) {
				case string:
					if v != "" {
						return v
					}
				case map[string]any:
					// Auth failures arrive as {"error":{"code":403,"message":"..."}}:
					// surface the message rather than the whole object re-serialised.
					for _, inner := range []string{"message", "detail"} {
						if s, ok := v[inner].(string); ok && s != "" {
							return s
						}
					}
				}
			}
		}
		return string(body)
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && string(trimmed) != "null" {
		return string(trimmed)
	}
	return fmt.Sprintf("HTTP %d", status)
}
