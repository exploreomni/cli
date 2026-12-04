package output

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	"github.com/charmbracelet/x/ansi"
)

// RowsTable renders plain text rows under their headers as a bordered table,
// in the order given, one line per row. Cells are sanitized and folded to one
// line.
//
// With width > 0 the table is fitted to that many columns for a terminal: the
// columns of URLs are narrowed first, then the widest of the rest, and cells
// are cut with an ellipsis; columns that still don't fit are left off with a
// note. A cell that is a URL becomes a terminal hyperlink and keeps its end,
// the part that tells one URL from the next, so it still opens when cut. With
// width <= 0 the table is as wide as its content and carries no hyperlinks.
func RowsTable(headers []string, rows [][]string, width int) string {
	n := len(headers)
	grid := make([][]string, 0, len(rows)+1)
	head := make([]string, n)
	for i, h := range headers {
		head[i] = singleLine(h)
	}
	grid = append(grid, head)
	for _, r := range rows {
		cells := make([]string, n)
		for i := range cells {
			if i < len(r) {
				cells[i] = strings.TrimSpace(singleLine(r[i]))
			}
		}
		grid = append(grid, cells)
	}

	natural := make([]int, n)
	for _, r := range grid {
		for i, c := range r {
			natural[i] = max(natural[i], min(lipgloss.Width(c), maxCellWidth))
		}
	}
	widths, dropped := natural, 0
	if width > 0 {
		urls := make([]bool, n)
		for i := range urls {
			urls[i] = urlColumn(grid[1:], i)
		}
		widths, dropped = fitColumns(natural, head, urls, width)
	}
	n = len(widths)

	for _, r := range grid {
		for i := 0; i < n; i++ {
			switch {
			case width > 0 && isURL(r[i]):
				r[i] = Link(cutLeft(r[i], widths[i]), r[i])
			default:
				r[i] = truncateCells(r[i], widths[i])
			}
		}
	}
	t := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(styleBorder).
		Headers(grid[0][:n]...).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				return styleHeader
			}
			return styleCell
		})
	for _, r := range grid[1:] {
		t.Row(r[:n]...)
	}
	out := t.Render()
	if dropped > 0 {
		out += "\n" + styleDim.Render(fmt.Sprintf("… and %d more column%s that don't fit", dropped, plural(dropped)))
	}
	return out
}

const (
	// maxCellWidth is the widest a cell is drawn, however wide the terminal.
	maxCellWidth = 60
	// minColumnWidth is the narrowest a column is squeezed to, unless its
	// content is narrower still.
	minColumnWidth = 8
)

// fitColumns narrows columns of the given natural widths until the table fits
// width terminal columns. A column keeps at least its header (up to
// minColumnWidth*2) or minColumnWidth, whichever is wider, and never grows
// past its content. Columns of URLs give up their room before any other, since
// a cut URL still opens. Trailing columns that can't fit even then are
// dropped; the count is returned.
func fitColumns(natural []int, headers []string, urls []bool, width int) ([]int, int) {
	widths := append([]int(nil), natural...)
	floor := make([]int, len(widths))
	for i := range widths {
		floor[i] = min(widths[i], max(minColumnWidth, min(lipgloss.Width(headers[i]), minColumnWidth*2)))
	}
	// Each column costs its width plus two columns of padding and a border,
	// and the table one more border.
	room := func(n int) int { return width - 3*n - 1 }
	sum := func(w []int) (total int) {
		for _, v := range w {
			total += v
		}
		return total
	}
	n := len(widths)
	for n > 1 && sum(floor[:n]) > room(n) {
		n--
	}
	widths = widths[:n]
	for sum(widths) > room(n) {
		pick := -1
		for i, w := range widths {
			if w <= floor[i] {
				continue
			}
			if pick < 0 || (urls[i] && !urls[pick]) || (urls[i] == urls[pick] && w > widths[pick]) {
				pick = i
			}
		}
		if pick < 0 {
			break // a single column wider than the terminal
		}
		widths[pick]--
	}
	return widths, len(natural) - n
}

// urlColumn reports whether every non-empty cell of a column is a URL, and
// at least one is.
func urlColumn(rows [][]string, col int) bool {
	found := false
	for _, r := range rows {
		if r[col] == "" {
			continue
		}
		if !isURL(r[col]) {
			return false
		}
		found = true
	}
	return found
}

// cutLeft keeps the last max columns of s, marking the cut with an ellipsis.
func cutLeft(s string, max int) string {
	if lipgloss.Width(s) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > max-1 {
		r = r[1:]
	}
	return "…" + string(r)
}

// Link makes text a terminal hyperlink to url, which a terminal that supports
// them opens on click. Text is returned as it is when url is not an http(s)
// URL.
func Link(text, url string) string {
	url = singleLine(url)
	if !isURL(url) {
		return text
	}
	return ansi.SetHyperlink(url) + text + ansi.ResetHyperlink()
}

func isURL(s string) bool {
	return (strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")) && !strings.ContainsAny(s, " \t")
}

// Dim styles secondary text: notes, hints and links under a result.
func Dim(s string) string { return styleDim.Render(s) }

// BrandColor is the accent color as a hex string, for styles built outside
// this package.
const BrandColor = string(omniPink)

// Accent styles a heading or marker in the brand color.
func Accent(s string) string { return styleBar.Render(s) }

// Warn styles an error or failure note.
func Warn(s string) string { return styleNeg.Render(s) }
