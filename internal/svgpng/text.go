package svgpng

import (
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// The fonts are compiled in rather than taken from the machine, so an SVG
// looks the same everywhere and scripts learn nothing about the host.
var (
	regular    = loadFont(goregular.TTF)
	bold       = loadFont(gobold.TTF)
	italic     = loadFont(goitalic.TTF)
	boldItalic = loadFont(gobolditalic.TTF)
	mono       = loadFont(gomono.TTF)
	monoBold   = loadFont(gomonobold.TTF)
)

func loadFont(ttf []byte) func() *sfnt.Font {
	return sync.OnceValue(func() *sfnt.Font {
		f, err := sfnt.Parse(ttf)
		if err != nil {
			panic("built-in font: " + err.Error())
		}
		return f
	})
}

func (st style) font() *sfnt.Font {
	switch {
	case st.mono && st.bold:
		return monoBold()
	case st.mono:
		return mono()
	case st.bold && st.italic:
		return boldItalic()
	case st.bold:
		return bold()
	case st.italic:
		return italic()
	}
	return regular()
}

// baselineShift is how far below the given y the letters' baseline sits.
func (st style) baselineShift() float64 {
	switch st.baseline {
	case "middle":
		return 0.27 * st.fontSize
	case "central":
		return 0.35 * st.fontSize
	case "hanging":
		return 0.73 * st.fontSize
	case "text-before-edge", "text-top", "before-edge":
		return 0.9 * st.fontSize
	case "text-after-edge", "text-bottom", "after-edge", "ideographic":
		return -0.21 * st.fontSize
	}
	return 0
}

// run is a piece of text in one style.
type run struct {
	text   string
	st     style
	attrs  map[string]string // presentation attributes from <tspan>s
	x, y   *float64          // absolute position, which starts a new chunk
	dx, dy float64
}

// text turns a <text> element into a group of glyph outlines. attrs and st are
// the element's own, already worked out.
func (rw *rewriter) text(n *node, attrs map[string]string, st style) *node {
	var runs []run
	first := run{st: st}
	rw.position(&first, attrs)
	runs = append(runs, first)
	rw.collectRuns(n, st, nil, &runs)
	collapseSpaces(runs)

	group := &node{name: "g", attrs: attrs}
	x, y := 0.0, 0.0
	for i := 0; i < len(runs); {
		// A chunk is everything up to the next absolute position. text-anchor
		// aligns it as a whole.
		end := i + 1
		for end < len(runs) && runs[end].x == nil && runs[end].y == nil {
			end++
		}
		chunk := runs[i:end]
		trimEnd(chunk)
		if chunk[0].x != nil {
			x = *chunk[0].x
		}
		if chunk[0].y != nil {
			y = *chunk[0].y
		}
		width := 0.0
		for _, r := range chunk {
			_, w := rw.outline(r.text, r.st, 0, 0, false)
			width += r.dx + w
		}
		switch chunk[0].st.anchor {
		case "middle":
			x -= width / 2
		case "end":
			x -= width
		}
		for _, r := range chunk {
			x += r.dx
			y += r.dy
			d, w := rw.outline(r.text, r.st, x, y+r.st.baselineShift(), true)
			if d != "" {
				path := &node{name: "path", attrs: map[string]string{}}
				for k, v := range r.attrs {
					path.attrs[k] = v
				}
				path.attrs["d"] = d
				group.children = append(group.children, path)
			}
			x += w
		}
		i = end
	}
	return group
}

// position moves the placement attributes out of attrs and into r.
func (rw *rewriter) position(r *run, attrs map[string]string) {
	if v, ok := attrs["x"]; ok {
		x := length(v, rw.viewW, r.st.fontSize, 0)
		r.x = &x
	}
	if v, ok := attrs["y"]; ok {
		y := length(v, rw.viewH, r.st.fontSize, 0)
		r.y = &y
	}
	r.dx = length(attrs["dx"], rw.viewW, r.st.fontSize, 0)
	r.dy = length(attrs["dy"], rw.viewH, r.st.fontSize, 0)
	for _, k := range []string{"x", "y", "dx", "dy"} {
		delete(attrs, k)
	}
}

func (rw *rewriter) collectRuns(n *node, st style, attrs map[string]string, runs *[]run) {
	for _, c := range n.children {
		switch c.name {
		case "":
			*runs = append(*runs, run{text: c.text, st: st, attrs: attrs})
		case "tspan", "a":
			childStyle := st
			own := rw.properties(c, &childStyle)
			if own["display"] == "none" || own["visibility"] == "hidden" {
				continue
			}
			lead := run{st: childStyle}
			rw.position(&lead, own)
			for k, v := range attrs {
				if _, set := own[k]; !set {
					own[k] = v
				}
			}
			*runs = append(*runs, lead)
			rw.collectRuns(c, childStyle, own, runs)
		case "title", "desc":
		default:
			rw.skip("<" + c.name + ">")
		}
	}
}

// collapseSpaces does what a browser does to white space: any amount becomes
// one space, and none is left at the start of a line.
func collapseSpaces(runs []run) {
	space := true // whether the last character kept was a space
	for i := range runs {
		if runs[i].x != nil || runs[i].y != nil {
			space = true
		}
		var b strings.Builder
		for _, c := range runs[i].text {
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				if !space {
					b.WriteByte(' ')
				}
				space = true
				continue
			}
			b.WriteRune(c)
			space = false
		}
		runs[i].text = b.String()
	}
}

func trimEnd(runs []run) {
	for i := len(runs) - 1; i >= 0; i-- {
		runs[i].text = strings.TrimRight(runs[i].text, " ")
		if runs[i].text != "" {
			return
		}
	}
}

// outline returns the path data for text with its baseline starting at x, y,
// and the text's width. With draw false it only measures.
func (rw *rewriter) outline(text string, st style, x, y float64, draw bool) (string, float64) {
	f := st.font()
	units := f.UnitsPerEm()
	ppem := fixed.I(int(units)) // one pixel per font unit, for exact outlines
	scale := st.fontSize / float64(units) / 64

	var buf sfnt.Buffer
	var d []byte
	pen := 0.0
	for _, c := range text {
		glyph, err := f.GlyphIndex(&buf, c)
		if err != nil || (glyph == 0 && !unicode.IsPrint(c)) {
			continue
		}
		if glyph == 0 {
			// The font's empty box is drawn in its place.
			rw.skip("character " + strconv.Quote(string(c)) + " (not in the built-in font)")
		}
		advance, err := f.GlyphAdvance(&buf, glyph, ppem, font.HintingNone)
		if err != nil {
			continue
		}
		if draw {
			rw.count(1)
			segments, err := f.LoadGlyph(&buf, glyph, ppem, nil)
			if err != nil {
				continue
			}
			for i, s := range segments {
				points := 1
				switch s.Op {
				case sfnt.SegmentOpMoveTo:
					if i > 0 {
						d = append(d, 'Z')
					}
					d = append(d, 'M')
				case sfnt.SegmentOpLineTo:
					d = append(d, 'L')
				case sfnt.SegmentOpQuadTo:
					d = append(d, 'Q')
					points = 2
				case sfnt.SegmentOpCubeTo:
					d = append(d, 'C')
					points = 3
				}
				for _, p := range s.Args[:points] {
					d = strconv.AppendFloat(d, x+pen+float64(p.X)*scale, 'f', 3, 64)
					d = append(d, ' ')
					d = strconv.AppendFloat(d, y+float64(p.Y)*scale, 'f', 3, 64)
					d = append(d, ' ')
				}
			}
			if len(segments) > 0 {
				d = append(d, 'Z')
			}
		}
		pen += float64(advance) * scale
	}
	return string(d), pen
}
