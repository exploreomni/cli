package output

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
)

// RowsTable renders plain text rows under their headers as a bordered table,
// in the order given. Cells are sanitized and folded to one line; a table wider
// than width has its columns narrowed to fit (width <= 0 leaves it as wide as
// its content).
func RowsTable(headers []string, rows [][]string, width int) string {
	clean := make([]string, len(headers))
	for i, h := range headers {
		clean[i] = singleLine(h)
	}
	t := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(styleBorder).
		Headers(clean...).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				return styleHeader
			}
			return styleCell
		})
	for _, r := range rows {
		cells := make([]string, len(headers))
		for i := range cells {
			if i < len(r) {
				cells[i] = truncateCells(singleLine(r[i]), 60)
			}
		}
		t.Row(cells...)
	}
	if width > 0 && lipgloss.Width(t.Render()) > width {
		t.Width(width)
	}
	return t.Render()
}

// Dim styles secondary text: notes, hints and links under a result.
func Dim(s string) string { return styleDim.Render(s) }

// Accent styles a heading or marker in the brand color.
func Accent(s string) string { return styleBar.Render(s) }

// Warn styles an error or failure note.
func Warn(s string) string { return styleNeg.Render(s) }
