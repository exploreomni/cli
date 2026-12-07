package chat

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// MaxAttachments is how many files one message can carry.
	MaxAttachments = 5
	// maxAttachMB is the raw size, in megabytes, all of a message's files can
	// add up to. The API caps base64 content at 16,000,000 bytes, about 12 MB
	// raw.
	maxAttachMB    = 12
	maxAttachBytes = maxAttachMB * 1_000_000
)

// attachTypes maps the file extensions that can be attached to their media types.
var attachTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".pdf":  "application/pdf",
}

// pathRE matches an absolute or home-relative path: single-quoted,
// double-quoted, or bare with backslash-escaped spaces, the three forms a
// terminal produces when a file is dropped onto it.
var pathRE = regexp.MustCompile(`'((?:/|~)[^']+)'|"((?:/|~)[^"]+)"|((?:/|~)(?:\\.|[^\s\\])+)`)

var unescapeRE = regexp.MustCompile(`\\(.)`)

// ExtractAttachments finds the image and PDF paths in a prompt that name
// existing files. It returns the prompt with each replaced by its file name,
// and the paths.
func ExtractAttachments(prompt string) (string, []string) {
	var found []string
	text := pathRE.ReplaceAllStringFunc(prompt, func(match string) string {
		m := pathRE.FindStringSubmatch(match)
		raw := m[1]
		if raw == "" {
			raw = m[2]
		}
		if raw == "" {
			raw = unescapeRE.ReplaceAllString(m[3], "$1")
		}
		path := expandHome(raw)
		if _, ok := attachTypes[strings.ToLower(filepath.Ext(path))]; !ok {
			return match
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return match
		}
		found = append(found, path)
		return filepath.Base(path)
	})
	return text, found
}

// LoadAttachments reads the files into attachments, refusing more files or
// more bytes than a message can carry. It also returns one line per file
// describing what was attached.
func LoadAttachments(paths []string) ([]Attachment, []string, error) {
	if len(paths) > MaxAttachments {
		return nil, nil, fmt.Errorf("at most %d files per message (%d given)", MaxAttachments, len(paths))
	}
	var (
		total int64
		out   []Attachment
		notes []string
	)
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return nil, nil, err
		}
		if total += info.Size(); total > maxAttachBytes {
			return nil, nil, fmt.Errorf("attachments are over %d MB in total, the most the API accepts", maxAttachMB)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		name := filepath.Base(path)
		out = append(out, Attachment{
			Data:     base64.StdEncoding.EncodeToString(data),
			MimeType: attachTypes[strings.ToLower(filepath.Ext(path))],
			Name:     name,
		})
		notes = append(notes, fmt.Sprintf("attached: %s (%d KB)", name, info.Size()/1024))
	}
	return out, notes, nil
}

// expandHome replaces a leading ~ with the user's home directory.
func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[1:])
		}
	}
	return path
}
