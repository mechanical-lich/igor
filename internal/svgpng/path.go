package svgpng

import (
	"math"
	"strconv"
	"strings"
)

type point struct{ x, y float64 }

// segment is one absolute path command: M, L, Q, C or Z.
type segment struct {
	op  byte
	pts []point
}

// parsePath reads SVG path data into absolute commands, with arcs turned into
// curves. ok is false if the data is malformed, in which case the segments up
// to the mistake are returned, which is what a browser draws.
//
// oksvg can read path data too, but misreads arc flags written without spaces,
// and loses an arc that spans exactly its own diameter.
func parsePath(d string) (segs []segment, ok bool) {
	s := &scanner{d: d}
	var cur, start, ctrl point // ctrl is the last control point, for S and T
	var cmd, prev byte

	for {
		s.space()
		if s.i == len(d) {
			return segs, true
		}
		if c := d[s.i]; strings.IndexByte("MmLlHhVvCcSsQqTtAaZz", c) >= 0 {
			cmd = c
			s.i++
		} else if cmd == 0 || cmd == 'Z' {
			return segs, false
		}
		if len(segs) == 0 && cmd != 'M' && cmd != 'm' {
			return segs, false
		}

		var base point
		if cmd >= 'a' {
			base = cur
		}
		pt := func() point { x := s.number(); return point{base.x + x, base.y + s.number()} }
		reflected := func(after string) point {
			if strings.IndexByte(after, prev) >= 0 {
				return point{2*cur.x - ctrl.x, 2*cur.y - ctrl.y}
			}
			return cur
		}

		op := cmd &^ 0x20 // upper case
		var seg []segment
		end := cur
		switch op {
		case 'M':
			end = pt()
			start = end
			seg = []segment{{'M', []point{end}}}
			cmd-- // further pairs are lines
		case 'L':
			end = pt()
			seg = []segment{{'L', []point{end}}}
		case 'H':
			end.x = base.x + s.number()
			seg = []segment{{'L', []point{end}}}
		case 'V':
			end.y = base.y + s.number()
			seg = []segment{{'L', []point{end}}}
		case 'C', 'S':
			c1 := reflected("CS")
			if op == 'C' {
				c1 = pt()
			}
			ctrl = pt()
			end = pt()
			seg = []segment{{'C', []point{c1, ctrl, end}}}
		case 'Q', 'T':
			c := reflected("QT")
			if op == 'Q' {
				c = pt()
			}
			ctrl = c
			end = pt()
			seg = []segment{{'Q', []point{c, end}}}
		case 'A':
			rx, ry, rot := s.number(), s.number(), s.number()
			large, sweep := s.flag(), s.flag()
			end = pt()
			seg = arc(cur, end, rx, ry, rot, large, sweep)
		case 'Z':
			end = start
			seg = []segment{{op: 'Z'}}
			cmd = 'Z' // the only command that cannot be repeated implicitly
		}
		if s.bad {
			return segs, false
		}
		if prev == 'Z' && op != 'M' && op != 'Z' {
			// Drawing on after closing starts a new subpath at the same place.
			segs = append(segs, segment{'M', []point{cur}})
		}
		segs = append(segs, seg...)
		cur, prev = end, op
	}
}

// arc turns an elliptical arc into curves, following the SVG specification's
// implementation notes (appendix B.2).
func arc(from, to point, rx, ry, rot float64, large, sweep bool) []segment {
	rx, ry = math.Abs(rx), math.Abs(ry)
	if from == to {
		return nil
	}
	if rx == 0 || ry == 0 {
		return []segment{{'L', []point{to}}}
	}
	sin, cos := math.Sincos(rot * math.Pi / 180)
	hx, hy := (from.x-to.x)/2, (from.y-to.y)/2
	x1, y1 := cos*hx+sin*hy, -sin*hx+cos*hy

	// Radii too small to reach are scaled up until they just do.
	if l := (x1*x1)/(rx*rx) + (y1*y1)/(ry*ry); l > 1 {
		rx *= math.Sqrt(l)
		ry *= math.Sqrt(l)
	}
	den := rx*rx*y1*y1 + ry*ry*x1*x1
	// Rounding can push this just below zero when the arc spans the diameter.
	k := math.Sqrt(math.Max(0, (rx*rx*ry*ry-den)/den))
	if large == sweep {
		k = -k
	}
	cx1, cy1 := k*rx*y1/ry, -k*ry*x1/rx
	cx := cos*cx1 - sin*cy1 + (from.x+to.x)/2
	cy := sin*cx1 + cos*cy1 + (from.y+to.y)/2

	a0 := math.Atan2((y1-cy1)/ry, (x1-cx1)/rx)
	a1 := math.Atan2((-y1-cy1)/ry, (-x1-cx1)/rx)
	delta := a1 - a0
	if sweep && delta < 0 {
		delta += 2 * math.Pi
	} else if !sweep && delta > 0 {
		delta -= 2 * math.Pi
	}

	n := int(math.Ceil(math.Abs(delta)/(math.Pi/2) - 1e-9))
	n = max(n, 1)
	step := delta / float64(n)
	t := 4.0 / 3 * math.Tan(step/4)
	at := func(x, y float64) point { // from the unit circle to the drawing
		return point{cx + cos*rx*x - sin*ry*y, cy + sin*rx*x + cos*ry*y}
	}
	segs := make([]segment, n)
	for i := range segs {
		s0, c0 := math.Sincos(a0 + step*float64(i))
		s1, c1 := math.Sincos(a0 + step*float64(i+1))
		end := at(c1, s1)
		if i == n-1 {
			end = to
		}
		segs[i] = segment{'C', []point{at(c0-t*s0, s0+t*c0), at(c1+t*s1, s1-t*c1), end}}
	}
	return segs
}

// pathData writes segments back as path data.
func pathData(segs []segment) string {
	var d []byte
	for _, s := range segs {
		d = append(d, s.op)
		for _, p := range s.pts {
			d = strconv.AppendFloat(d, p.x, 'f', 4, 64)
			d = append(d, ' ')
			d = strconv.AppendFloat(d, p.y, 'f', 4, 64)
			d = append(d, ' ')
		}
	}
	return string(d)
}

// subpaths returns the points, control points included, of the first and the
// last subpath.
func subpaths(segs []segment) (first, last []point) {
	subs := 0
	for _, s := range segs {
		switch s.op {
		case 'M':
			if subs++; subs == 2 {
				first = last
			}
			last = nil
		case 'Z':
			last = append(last, last[0])
		}
		last = append(last, s.pts...)
	}
	if subs < 2 {
		first = last
	}
	return first, last
}

// scanner reads the numbers in path data. bad is set, and stays set, once
// something other than what was asked for is found.
type scanner struct {
	d   string
	i   int
	bad bool
}

func (s *scanner) space() {
	for s.i < len(s.d) && strings.IndexByte(" \t\r\n\f,", s.d[s.i]) >= 0 {
		s.i++
	}
}

func (s *scanner) number() float64 {
	s.space()
	from := s.i
	digits := func() (n int) {
		for s.i < len(s.d) && s.d[s.i] >= '0' && s.d[s.i] <= '9' {
			s.i++
			n++
		}
		return n
	}
	sign := func() {
		if s.i < len(s.d) && (s.d[s.i] == '-' || s.d[s.i] == '+') {
			s.i++
		}
	}
	sign()
	n := digits()
	if s.i < len(s.d) && s.d[s.i] == '.' {
		s.i++
		n += digits()
	}
	if n == 0 {
		s.bad = true
		return 0
	}
	if mark := s.i; s.i < len(s.d) && (s.d[s.i] == 'e' || s.d[s.i] == 'E') {
		s.i++
		sign()
		if digits() == 0 {
			s.i = mark
		}
	}
	f, err := strconv.ParseFloat(s.d[from:s.i], 64)
	if err != nil {
		s.bad = true
	}
	return f
}

// flag reads a single 0 or 1, which need not be separated from what follows.
func (s *scanner) flag() bool {
	s.space()
	if s.i < len(s.d) && (s.d[s.i] == '0' || s.d[s.i] == '1') {
		s.i++
		return s.d[s.i-1] == '1'
	}
	s.bad = true
	return false
}
