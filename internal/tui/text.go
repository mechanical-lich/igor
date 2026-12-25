package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The colours are the terminal's own sixteen, so they suit its theme, and
// nothing is told by colour alone.
var (
	bold    = lipgloss.NewStyle().Bold(true)
	faint   = lipgloss.NewStyle().Faint(true)
	accent  = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	warning = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	bad     = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	chosen  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
)

// clean makes text safe to draw. Everything shown that igor did not write
// itself goes through here: a tool's result can hold bytes from any file or web
// page, and an escape sequence in it could move the cursor, recolour the screen
// or hide what follows. Such characters are shown as visible symbols instead of
// being removed, so that nothing can pretend not to be there.
func clean(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ReplaceAll(s, "\r\n", "\n") {
		switch {
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteString("    ")
		case r < 0x20:
			b.WriteRune(0x2400 + r) // the symbol for that control character
		case r == 0x7f:
			b.WriteRune('␡')
		case r == 0x200c, r == 0x200d, r == 0xfe0e, r == 0xfe0f, r == 0xad, r == 0xfeff:
			// These join or vary their neighbours and show nothing themselves.
			// Terminals disagree on how wide the outcome is, which would
			// garble the line.
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r == 0x3000:
			b.WriteString("  ") // twice as wide as other spaces
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(unicode.ReplacementChar)
		}
	}
	return b.String()
}

// oneLine is clean text with every run of white space made a single space.
func oneLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

// fit makes a line exactly w cells wide.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if ansi.StringWidth(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

// wrap breaks clean text into lines at most w cells wide, between words where
// it can.
func wrap(s string, w int) []string {
	return strings.Split(lipgloss.Wrap(s, max(1, w), ""), "\n")
}

// wrapIndented does the same for text in which some lines are indented, such as
// "  Runs:  x". What wraps keeps the indent of its line.
func wrapIndented(s string, w int) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		text := strings.TrimLeft(line, " ")
		margin := line[:min(len(line)-len(text), w/2)]
		out = append(out, indent(wrap(text, w-len(margin)), margin, margin)...)
	}
	return out
}

// wrapExact breaks clean text into lines without touching its spacing, for
// code and the output of tools.
func wrapExact(s string, w int) []string {
	return strings.Split(ansi.Hardwrap(s, max(1, w), true), "\n")
}

func indent(lines []string, first, rest string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = rest + line
		if i == 0 {
			out[i] = first + line
		}
	}
	return out
}

func styleAll(lines []string, style lipgloss.Style) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = style.Render(line)
	}
	return out
}

var (
	headingRE = regexp.MustCompile(`^#{1,6} +(.*)$`)
	bulletRE  = regexp.MustCompile(`^( *)([-*+]|\d{1,3}[.)]) +(.*)$`)
	codeRE    = regexp.MustCompile("`[^`]+`")
	boldRE    = regexp.MustCompile(`(^|[^\w*])\*\*([^\s*](?:[^*]*[^\s*])?)\*\*($|[^\w*])`)
)

// markdown lays out an answer, making its headings, lists, bold text and code
// easier to read. It works line by line and never leaves anything out, unlike
// a full Markdown renderer, which drops whatever looks like HTML, "List<int>"
// included.
func markdown(text string, w int) []string {
	var out []string
	fenced := false
	for _, line := range strings.Split(strings.TrimRight(clean(text), "\n "), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			out = append(out, styleAll(wrapExact(line, w), faint)...)
			continue
		}
		if fenced {
			out = append(out, styleAll(wrapExact(line, w), accent)...)
			continue
		}
		if m := headingRE.FindStringSubmatch(line); m != nil {
			out = append(out, styleAll(wrap(m[1], w), bold)...)
			continue
		}
		if m := bulletRE.FindStringSubmatch(line); m != nil && len(m[1]) < w/2 {
			first := m[1] + m[2] + " "
			out = append(out, indent(wrap(inline(m[3]), w-len(first)), first, strings.Repeat(" ", len(first)))...)
			continue
		}
		out = append(out, wrap(inline(line), w)...)
	}
	return out
}

// inline styles the bold text and code within a line.
func inline(line string) string {
	var b strings.Builder
	embolden := func(s string) string {
		// Twice, because a match uses up the character after it, which the
		// next match may need before it.
		for range 2 {
			s = boldRE.ReplaceAllStringFunc(s, func(match string) string {
				m := boldRE.FindStringSubmatch(match)
				return m[1] + bold.Render(m[2]) + m[3]
			})
		}
		return s
	}
	at := 0
	for _, span := range codeRE.FindAllStringIndex(line, -1) {
		b.WriteString(embolden(line[at:span[0]]))
		b.WriteString(accent.Render(line[span[0]:span[1]]))
		at = span[1]
	}
	b.WriteString(embolden(line[at:]))
	return b.String()
}

// arguments lays out a tool call's JSON arguments for reading: text values with
// their real line breaks, which matters most when igor writes a plugin.
func arguments(raw string) string {
	var args map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&args) != nil || dec.More() || len(args) == 0 {
		return raw
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		value, ok := args[k].(string)
		if !ok {
			encoded, _ := json.Marshal(args[k])
			value = string(encoded)
		}
		sep := " "
		if strings.Contains(value, "\n") {
			sep = "\n"
		}
		fmt.Fprintf(&b, "%s:%s%s\n", k, sep, value)
	}
	return strings.TrimRight(b.String(), "\n")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
