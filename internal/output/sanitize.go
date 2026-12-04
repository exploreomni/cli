package output

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Text from the API and the warehouse is data, not terminal instructions: an
// ESC in a value would otherwise let it retitle the window or write the
// clipboard (OSC 52) when rendered. JSON and passed-through payloads are
// written as they arrived; only human rendering goes through these.

// sanitize drops control characters, keeping newlines and tabs.
func sanitize(s string) string {
	if strings.IndexFunc(s, isUnsafe) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isUnsafe(r) {
			return -1
		}
		return r
	}, s)
}

// singleLine sanitizes text bound for one cell of a layout, where a newline
// would break the rows.
func singleLine(s string) string {
	s = sanitize(s)
	if strings.ContainsAny(s, "\n\t") {
		s = strings.NewReplacer("\n", " ", "\t", " ").Replace(s)
	}
	return s
}

// Sanitize drops control characters from API or warehouse text bound for the
// terminal, keeping newlines and tabs.
func Sanitize(s string) string { return sanitize(s) }

// SingleLine sanitizes text and folds newlines and tabs into spaces, for a
// value that has to stay on one line.
func SingleLine(s string) string { return singleLine(s) }

func isUnsafe(r rune) bool {
	return unicode.IsControl(r) && r != '\n' && r != '\t'
}

// sanitizeJSON cleans every string and key in a decoded JSON value.
func sanitizeJSON(v any) any {
	switch x := v.(type) {
	case string:
		return sanitize(x)
	case []any:
		for i := range x {
			x[i] = sanitizeJSON(x[i])
		}
	case map[string]any:
		var dirty []string
		for k, val := range x {
			x[k] = sanitizeJSON(val)
			if sanitize(k) != k {
				dirty = append(dirty, k)
			}
		}
		// "ab" and "a\x00b" both clean to "ab"; number the collision rather than drop a field.
		sort.Strings(dirty)
		for _, k := range dirty {
			clean := sanitize(k)
			for n := 2; ; n++ {
				if _, taken := x[clean]; !taken {
					break
				}
				clean = fmt.Sprintf("%s (%d)", sanitize(k), n)
			}
			x[clean] = x[k]
			delete(x, k)
		}
	}
	return v
}
