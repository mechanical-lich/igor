package eval

import (
	"regexp"
	"strings"
	"unicode"
)

// escapeRE matches a backslash escape as Markdown defines it: only before
// ASCII punctuation. Any other backslash is just a backslash.
var escapeRE = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")

// escaped is added to an escaped character while the formatting around it is
// taken away, so that it does not count as formatting itself. The result is in
// Unicode's private use area, which no answer has a reason to contain.
const escaped = 0xE000

// plainText takes away Markdown formatting that could hide a correct value from
// a pattern: escapes, as in keen\_lynx53, and markers for emphasis and code, as
// in _50_ or keen*_*lynx53. Special spaces and hyphens become ordinary ones.
//
// It must not turn a wrong answer into a right one, so it never brings two
// letters or digits together: 2*5*3 stays as it is. That rule is stricter than
// Markdown's own.
func plainText(answer string) string {
	text := escapeRE.ReplaceAllStringFunc(answer, func(s string) string { return string(rune(s[1]) + escaped) })
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = dropMarkers([]rune(line))
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r > escaped && r < escaped+0x7f:
			return r - escaped
		case r == '\u2010', r == '\u2011': // a hyphen, and one that does not break
			return '-'
		case unicode.Is(unicode.Zs, r): // no-break, thin and other such spaces
			return ' '
		}
		return r
	}, strings.Join(lines, "\n"))
}

// dropMarkers removes pairs of markers from one line. A marker without a
// partner stays, since it may be a sign or part of a name.
func dropMarkers(line []rune) string {
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	at := func(i int) rune {
		if i < 0 || i >= len(line) {
			return ' '
		}
		return line[i]
	}
	// beside is the nearest character that is not a marker itself. An
	// underscore may well be part of the value.
	beside := func(i, step int) rune {
		for at(i) == '*' || at(i) == '`' {
			i += step
		}
		return at(i)
	}

	type run struct{ start, end int }
	open := map[string]run{} // the last one of each kind that has no partner yet
	drop := make([]bool, len(line))
	for start := 0; start < len(line); {
		end := start + 1
		if !strings.ContainsRune("*_`", line[start]) {
			start = end
			continue
		}
		for at(end) == line[start] {
			end++
		}
		here, kind := run{start, end}, string(line[start:end])
		before, after := beside(start-1, -1), beside(end, 1)
		opens, closes := !unicode.IsSpace(at(end)), !unicode.IsSpace(at(start-1))
		if line[start] == '_' { // inside a name it is no marker
			opens, closes = opens && !word(before), closes && !word(after)
		}
		partner, waiting := open[kind]
		switch {
		case word(before) && word(after):
		case closes && waiting:
			for _, r := range []run{partner, here} {
				for i := r.start; i < r.end; i++ {
					drop[i] = true
				}
			}
			delete(open, kind)
		case opens:
			open[kind] = here
		}
		start = end
	}
	var b strings.Builder
	for i, r := range line {
		if !drop[i] {
			b.WriteRune(r)
		}
	}
	return b.String()
}
