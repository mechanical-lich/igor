package review

import "strings"

// edit is one line of a comparison: ' ' for a line in both texts, '-' for one
// only in the old and '+' for one only in the new.
type edit struct {
	op   byte
	text string
}

// maxEdits bounds the work of finding the shortest comparison, which grows with
// the square of it. Texts that differ more than this have little in common, and
// are shown as one replaced by the other.
const maxEdits = 1000

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if last := len(lines) - 1; lines[last] == "" {
		return lines[:last]
	}
	// A last line that is not ended is another line than one that is, or a
	// change in just that would show nothing.
	lines[len(lines)-1] += " (no line break at the end)"
	return lines
}

// compare returns the lines of both texts in order.
func compare(before, after string) []edit {
	a, b := splitLines(before), splitLines(after)
	var head, tail []edit
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		head = append(head, edit{' ', a[0]})
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		tail = append(tail, edit{' ', a[len(a)-1]})
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	out := append(head, shortest(a, b)...)
	for i := len(tail) - 1; i >= 0; i-- {
		out = append(out, tail[i])
	}
	return out
}

// shortest is Myers' algorithm: it finds the fewest lines to remove and add.
func shortest(a, b []string) []edit {
	n, m := len(a), len(b)
	limit := min(n+m, maxEdits)
	// v[k] is how far along a the best path on diagonal k has come, where k is
	// the place in a less the place in b. trail keeps v as it was at each step.
	v := make([]int, 2*limit+3)
	at := func(k int) int { return k + limit + 1 }
	var trail [][]int
	for d := 0; d <= limit; d++ {
		trail = append(trail, append([]int(nil), v[at(-d)-1:at(d)+2]...))
		for k := -d; k <= d; k += 2 {
			x := v[at(k-1)] + 1
			if k == -d || k != d && v[at(k-1)] < v[at(k+1)] {
				x = v[at(k+1)]
			}
			for x < n && x-k < m && a[x] == b[x-k] {
				x++
			}
			v[at(k)] = x
			if x >= n && x-k >= m {
				return walkBack(a, b, trail)
			}
		}
	}
	var out []edit
	for _, line := range a {
		out = append(out, edit{'-', line})
	}
	for _, line := range b {
		out = append(out, edit{'+', line})
	}
	return out
}

func walkBack(a, b []string, trail [][]int) []edit {
	var back []edit
	x, y := len(a), len(b)
	for d := len(trail) - 1; d >= 0; d-- {
		v := func(k int) int { return trail[d][k+d+1] }
		k := x - y
		from := k - 1
		if k == -d || k != d && v(k-1) < v(k+1) {
			from = k + 1
		}
		px := v(from)
		py := px - from
		if d == 0 {
			px, py = 0, 0
		}
		for x > px && y > py && a[x-1] == b[y-1] {
			x, y = x-1, y-1
			back = append(back, edit{' ', a[x]})
		}
		if d == 0 {
			break
		}
		if from == k+1 {
			y--
			back = append(back, edit{'+', b[y]})
		} else {
			x--
			back = append(back, edit{'-', a[x]})
		}
	}
	out := make([]edit, len(back))
	for i, e := range back {
		out[len(back)-1-i] = e
	}
	return out
}
