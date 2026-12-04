package chat

import (
	"encoding/csv"
	"fmt"
	"strings"

	"github.com/exploreomni/omni-cli/internal/output"
)

// BlockKind says how a piece of the chat is shown.
type BlockKind int

const (
	// BlockUser is a prompt the user sent.
	BlockUser BlockKind = iota
	// BlockAnswer is Omni's markdown answer, with any result rows and link.
	BlockAnswer
	// BlockNote is a short remark from the chat itself.
	BlockNote
	// BlockError is something that went wrong.
	BlockError
	// BlockOutput is a command's output, shown as written.
	BlockOutput
)

// promptGlyph marks the user's input and their messages in the transcript.
const promptGlyph = "❯"

// maxTableRows is how many result rows an answer shows under its text.
const maxTableRows = 12

// Block is one piece of the chat: a prompt, an answer, or a command's output.
type Block struct {
	Kind BlockKind
	Text string
	// CSV holds an answer's result rows, and URL its link in the Omni app.
	CSV string
	URL string
}

// Render styles the block for a terminal width columns wide.
func (b Block) Render(width int) string {
	switch b.Kind {
	case BlockUser:
		return wrap(styleBold.Render(output.Sanitize(b.Text)), width, output.Accent(promptGlyph+" "), "  ")
	case BlockAnswer:
		parts := []string{RenderMarkdown(b.Text, width)}
		if t := csvTable(b.CSV, width); t != "" {
			parts = append(parts, t)
		}
		if b.URL != "" {
			parts = append(parts, output.Dim(output.SingleLine(b.URL)))
		}
		return strings.Join(parts, "\n")
	case BlockNote:
		return output.Dim(wrap(output.Sanitize(b.Text), width, "", ""))
	case BlockError:
		return output.Warn(wrap(output.Sanitize(b.Text), width, "", ""))
	default:
		return output.Sanitize(b.Text)
	}
}

// Plain is the block as unstyled text: the markdown as it was written.
func (b Block) Plain() string {
	switch b.Kind {
	case BlockUser:
		return "> " + output.Sanitize(b.Text)
	case BlockAnswer:
		parts := []string{output.Sanitize(b.Text)}
		if t := csvTable(b.CSV, 0); t != "" {
			parts = append(parts, t)
		}
		if b.URL != "" {
			parts = append(parts, output.SingleLine(b.URL))
		}
		return strings.Join(parts, "\n")
	default:
		return output.Sanitize(b.Text)
	}
}

// csvTable renders the first rows of a CSV result as a table, with a note
// when there are more. It returns "" when there are no data rows.
func csvTable(text string, width int) string {
	rows := parseCSV(text)
	if len(rows) < 2 {
		return ""
	}
	data := rows[1:]
	more := 0
	if len(data) > maxTableRows {
		more = len(data) - maxTableRows
		data = data[:maxTableRows]
	}
	out := output.RowsTable(rows[0], data, width)
	if more > 0 {
		out += "\n" + output.Dim(fmt.Sprintf("… %d more rows (/csv for all)", more))
	}
	return out
}

func parseCSV(text string) [][]string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	rows, _ := r.ReadAll()
	return rows
}
