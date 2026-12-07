package chat

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/exploreomni/omni-cli/internal/output"
)

var (
	styleBold   = lipgloss.NewStyle().Bold(true)
	styleItalic = lipgloss.NewStyle().Italic(true)
	styleCode   = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
)

var (
	reEscape  = regexp.MustCompile("\\\\([~*_`#\\[\\]()>|-])")
	reCode    = regexp.MustCompile("`([^`]+)`")
	reBold    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reItalic  = regexp.MustCompile(`(^|[^\w*])\*([^*\s][^*]*?)\*([^\w*]|$)`)
	reLink    = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	reHeading = regexp.MustCompile(`^(#{1,6})\s+(.*)`)
	reRule    = regexp.MustCompile(`^\s*(-{3,}|\*{3,}|_{3,})\s*$`)
	reBullet  = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)`)
	reQuote   = regexp.MustCompile(`^(\s*)>\s?(.*)`)
	reDivider = regexp.MustCompile(`^:?-{2,}:?$`)
)

// shielded is where a literal character is parked while the inline patterns
// run, so an escaped or code-span "*" or "[" isn't read as markup. Text is
// cleared of that range first (unpark), so nothing in it can come back as a
// character it never was.
const shielded = 0xE000

// unpark drops the characters of the shielded range from text.
func unpark(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= shielded && r < shielded+0x80 {
			return -1
		}
		return r
	}, s)
}

func shield(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x80 {
			return shielded + r
		}
		return r
	}, s)
}

func unshield(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= shielded && r < shielded+0x80 {
			return r - shielded
		}
		return r
	}, s)
}

// RenderMarkdown styles the markdown Omni answers use (headings, bullets,
// quotes, rules, bold, italic, code, links and pipe tables) for a terminal,
// wrapped to width columns; width <= 0 leaves lines unwrapped. Control
// characters in the text are dropped.
func RenderMarkdown(text string, width int) string {
	lines := strings.Split(unpark(output.Sanitize(text)), "\n")
	var out []string
	inCode := false
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			inCode = !inCode
		case inCode:
			out = append(out, "    "+output.Dim(line))
		case isTableRow(trimmed):
			j := i
			for j < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[j]), "|") {
				j++
			}
			out = append(out, pipeTable(lines[i:j], width))
			i = j - 1
		case reHeading.MatchString(line):
			m := reHeading.FindStringSubmatch(line)
			out = append(out, wrap(styleBold.Render(inline(m[2])), width, "", ""))
		case reRule.MatchString(line):
			out = append(out, output.Dim(strings.Repeat("─", ruleWidth(width))))
		case reBullet.MatchString(line):
			m := reBullet.FindStringSubmatch(line)
			out = append(out, wrap(inline(m[2]), width, m[1]+"  • ", m[1]+"    "))
		case reQuote.MatchString(line):
			m := reQuote.FindStringSubmatch(line)
			bar := m[1] + output.Dim("│") + " "
			out = append(out, wrap(inline(m[2]), width, bar, bar))
		default:
			out = append(out, wrap(inline(line), width, "", ""))
		}
	}
	return strings.Join(out, "\n")
}

// inline styles the markup inside one line of text.
func inline(s string) string {
	s = reEscape.ReplaceAllStringFunc(s, func(m string) string { return shield(m[1:]) })
	s = reCode.ReplaceAllStringFunc(s, func(m string) string {
		return styleCode.Render(shield(m[1 : len(m)-1]))
	})
	s = reLink.ReplaceAllStringFunc(s, func(m string) string {
		parts := reLink.FindStringSubmatch(m)
		return parts[1] + " " + output.Dim(shield("("+parts[2]+")"))
	})
	s = reBold.ReplaceAllStringFunc(s, func(m string) string {
		return styleBold.Render(m[2 : len(m)-2])
	})
	s = reItalic.ReplaceAllStringFunc(s, func(m string) string {
		parts := reItalic.FindStringSubmatch(m)
		return parts[1] + styleItalic.Render(parts[2]) + parts[3]
	})
	return unshield(s)
}

func isTableRow(trimmed string) bool {
	return strings.HasPrefix(trimmed, "|") && strings.Contains(trimmed[1:], "|")
}

// pipeTable renders a markdown pipe table, its first row as the header.
func pipeTable(lines []string, width int) string {
	var rows [][]string
	for _, line := range lines {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		divider := true
		for i, c := range cells {
			c = strings.TrimSpace(c)
			divider = divider && reDivider.MatchString(c)
			// A cell holds plain text: a link keeps its label, or its URL
			// when the two are the same.
			c = reLink.ReplaceAllString(c, "$1")
			cells[i] = strings.NewReplacer("**", "", "`", "", `\|`, "|").Replace(c)
		}
		if !divider {
			rows = append(rows, cells)
		}
	}
	if len(rows) == 0 {
		return ""
	}
	return output.RowsTable(rows[0], rows[1:], width)
}

// wrap breaks text to width columns, starting the first line with first and
// the lines after it with rest.
func wrap(text string, width int, first, rest string) string {
	if width <= 0 {
		return first + text
	}
	room := width - lipgloss.Width(first)
	if room < 10 {
		room = 10
	}
	lines := strings.Split(ansi.Wrap(text, room, ""), "\n")
	for i, l := range lines {
		if i == 0 {
			lines[i] = first + l
		} else {
			lines[i] = rest + l
		}
	}
	return strings.Join(lines, "\n")
}

func ruleWidth(width int) int {
	if width <= 0 || width > 40 {
		return 40
	}
	return width
}
