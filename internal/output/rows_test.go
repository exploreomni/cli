package output

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

var wideRows = [][]string{
	{"88222", "Partner Infinite lambda", "Latest QS invoicing status inquiry", "Waiting on Customer", "Jon Bale", "2026-12-04 01:19:17.967", "https://app.usepylon.com/issues?issueNumber=88222"},
	{"88224", "Totemic", "Client-facing implementation perspective", "New", "Eoghan McNamara", "2026-12-04 01:58:07.988", "https://app.usepylon.com/issues?issueNumber=88224"},
	{"88254", "Cedar", "Sample query save errors for missing base views", "New", "", "2026-12-04 07:18:21.866", "https://app.usepylon.com/issues?issueNumber=88254"},
}

var wideHeaders = []string{"Ticket", "Account", "Title", "Status", "Assignee", "Created", "Link"}

func TestRowsTableFitsWidthOneLinePerRow(t *testing.T) {
	for _, width := range []int{160, 107, 80, 60} {
		got := RowsTable(wideHeaders, wideRows, width)
		lines := strings.Split(got, "\n")
		for i, l := range lines {
			if w := lipgloss.Width(l); w > width {
				t.Errorf("width %d: line %d is %d columns wide", width, i, w)
			}
		}
		// Top border, header, separator, one line per row, bottom border.
		table := lines
		if strings.Contains(lines[len(lines)-1], "more column") {
			table = lines[:len(lines)-1]
		}
		if len(table) != len(wideRows)+4 {
			t.Errorf("width %d: table is %d lines, want %d (one per row):\n%s", width, len(table), len(wideRows)+4, got)
		}
		if !strings.Contains(got, "Ticket") || !strings.Contains(got, "88254") {
			t.Errorf("width %d: first column lost:\n%s", width, got)
		}
	}
}

func TestRowsTableNarrowsWidestColumnsFirst(t *testing.T) {
	got := RowsTable(wideHeaders, wideRows, 107)
	// Short columns keep their content whole; the long ones give up the room.
	for _, want := range []string{"Status", "Assignee", "Created", "Jon Bale", "Totemic", "Cedar", "…r=88222", "…r=88254"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q was cut at width 107:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "…") {
		t.Errorf("nothing was cut to fit 107 columns:\n%s", got)
	}
	if strings.Contains(got, "more column") {
		t.Errorf("columns dropped at width 107, where narrowing is enough:\n%s", got)
	}
}

func TestRowsTableKeepsWhatFits(t *testing.T) {
	got := RowsTable(wideHeaders, wideRows, 170)
	// At 170 columns only the links need cutting.
	for _, want := range []string{"Partner Infinite lambda", "Sample query save errors for missing base views", "Waiting on Customer", "Eoghan McNamara", "2026-12-04 07:18:21.866"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q was cut at width 170:\n%s", want, got)
		}
	}
}

func TestRowsTableDropsColumnsThatCannotFit(t *testing.T) {
	got := RowsTable(wideHeaders, wideRows, 40)
	if !strings.Contains(got, "more column") {
		t.Fatalf("no note about dropped columns at width 40:\n%s", got)
	}
	if strings.Contains(got, "Link") {
		t.Errorf("the last column survived at width 40:\n%s", got)
	}
	for i, l := range strings.Split(got, "\n") {
		if w := lipgloss.Width(l); w > 40 {
			t.Errorf("line %d is %d columns wide", i, w)
		}
	}
}

func TestRowsTableLinksURLsOnlyForATerminal(t *testing.T) {
	url := wideRows[0][6]
	fitted := RowsTable(wideHeaders, wideRows, 80)
	if !strings.Contains(fitted, "\x1b]8;;"+url) {
		t.Errorf("a cut URL is not a hyperlink to the whole URL:\n%q", fitted)
	}
	plain := RowsTable(wideHeaders, wideRows, 0)
	if strings.Contains(plain, "\x1b]8") {
		t.Error("an unfitted table carries hyperlink escapes")
	}
	if !strings.Contains(plain, url) || !strings.Contains(plain, "Sample query save errors for missing base views") {
		t.Errorf("an unfitted table cut its content:\n%s", plain)
	}
}

func TestRowsTableSanitizesCells(t *testing.T) {
	got := RowsTable([]string{"a\x1b[31m"}, [][]string{{"line one\nline two\x07"}, {}}, 0)
	if strings.ContainsAny(got, "\x1b\x07") || !strings.Contains(got, "line one line two") {
		t.Errorf("cells not sanitized and folded:\n%q", got)
	}
}
