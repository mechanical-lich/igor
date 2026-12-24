package svgpng

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/srwiley/oksvg"
)

const (
	maxDepth = 200     // nesting of elements, and of <use> references
	maxNodes = 200_000 // elements and glyphs written, so <use> cannot explode
)

// node is one XML element. text is set, and name empty, for character data.
type node struct {
	name     string
	attrs    map[string]string
	children []*node
	text     string
}

// document is an SVG rewritten for oksvg.
type document struct {
	xml           []byte
	width, height float64 // natural size in pixels
	skipped       []string
}

// style is the inherited properties the rewrite needs to know. The rest, such
// as fill, are passed on as attributes and inherited by oksvg.
type style struct {
	fontSize           float64
	bold, italic, mono bool
	anchor, baseline   string
	strokeWidth        float64
	color              string
	markerStart        string
	markerEnd          string
}

var initialStyle = style{fontSize: 16, strokeWidth: 1, color: "black"}

type rewriter struct {
	ids     map[string]*node
	css     map[string]map[string]string // selector -> properties
	skipped map[string]bool
	viewW   float64
	viewH   float64
	depth   int
	written int
}

// errTooBig is raised with panic from deep inside the rewrite and turned back
// into an error by rewrite.
var errTooBig = errors.New("the SVG is too complex to convert")

func rewrite(src string) (doc *document, err error) {
	defer func() {
		if r := recover(); r != nil {
			if r != errTooBig {
				panic(r)
			}
			doc, err = nil, errTooBig
		}
	}()

	root, err := parse(src)
	if err != nil {
		return nil, err
	}
	rw := &rewriter{ids: map[string]*node{}, css: map[string]map[string]string{}, skipped: map[string]bool{}}
	var gradients []*node
	rw.index(root, &gradients)

	doc = &document{}
	attrs, err := rw.size(root, doc)
	if err != nil {
		return nil, err
	}

	st := initialStyle
	for k, v := range rw.properties(root, &st) {
		switch k {
		case "x", "y", "width", "height", "viewBox":
		default:
			attrs[k] = v
		}
	}
	out := &node{name: "svg", attrs: attrs}
	// Gradients go first because oksvg needs them defined before their use.
	for _, g := range gradients {
		out.children = append(out.children, rw.gradient(g))
	}
	out.children = append(out.children, rw.convertAll(root.children, st)...)

	var buf bytes.Buffer
	out.write(&buf)
	doc.xml = buf.Bytes()
	for s := range rw.skipped {
		doc.skipped = append(doc.skipped, s)
	}
	sort.Strings(doc.skipped)
	return doc, nil
}

// parse reads the document into a tree of nodes.
func parse(src string) (*node, error) {
	dec := xml.NewDecoder(strings.NewReader(src))
	dec.CharsetReader = oksvg.NewReaderLabel
	dec.Entity = xml.HTMLEntity

	var root *node
	var stack []*node
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("not a valid SVG: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{name: t.Name.Local, attrs: map[string]string{}}
			if t.Name.Space != "" && t.Name.Space != "http://www.w3.org/2000/svg" {
				n.name = "metadata" // an editor's private data; not drawn
			}
			for _, a := range t.Attr {
				if a.Name.Space == "" || a.Name.Local == "href" {
					n.attrs[a.Name.Local] = a.Value
				}
			}
			if len(stack) == 0 {
				if n.name != "svg" || root != nil {
					return nil, fmt.Errorf("not an SVG: expected one <svg> element, found <%s>", t.Name.Local)
				}
				root = n
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, n)
			}
			if stack = append(stack, n); len(stack) > maxDepth {
				return nil, errTooBig
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, &node{text: string(t)})
			}
		}
	}
	if root == nil {
		return nil, errors.New("not an SVG: there is no <svg> element")
	}
	return root, nil
}

// index records ids, style sheets and gradients before anything refers to them.
func (rw *rewriter) index(n *node, gradients *[]*node) {
	if id := n.attrs["id"]; id != "" && rw.ids[id] == nil {
		rw.ids[id] = n
	}
	switch n.name {
	case "style":
		var css strings.Builder
		for _, c := range n.children {
			css.WriteString(c.text)
		}
		rw.parseCSS(css.String())
	case "linearGradient", "radialGradient":
		*gradients = append(*gradients, n)
	}
	for _, c := range n.children {
		rw.index(c, gradients)
	}
}

// size works out the natural size and returns the root's viewBox attribute.
func (rw *rewriter) size(root *node, doc *document) (map[string]string, error) {
	// A percentage depends on the page the SVG is shown in, so it says nothing.
	abs := func(name string) float64 {
		if v := root.attrs[name]; !strings.HasSuffix(strings.TrimSpace(v), "%") {
			return math.Max(0, length(v, 0, 16, 0))
		}
		return 0
	}
	w, h := abs("width"), abs("height")

	box := []float64{0, 0, w, h}
	if v, ok := root.attrs["viewBox"]; ok {
		nums, err := oksvg.ReadFloatList(v)
		if err != nil || len(nums) != 4 || !(nums[2] > 0) || !(nums[3] > 0) {
			return nil, fmt.Errorf("the SVG has a bad viewBox: %q", v)
		}
		box = nums
	}
	rw.viewW, rw.viewH = box[2], box[3]
	if rw.viewW == 0 || rw.viewH == 0 {
		return nil, errors.New("the SVG has no size: give the <svg> element a viewBox, or a width and height")
	}

	switch {
	case w == 0 && h == 0:
		w, h = rw.viewW, rw.viewH
	case w == 0:
		w = h * rw.viewW / rw.viewH
	case h == 0:
		h = w * rw.viewH / rw.viewW
	}
	doc.width, doc.height = w, h
	return map[string]string{"viewBox": fmt.Sprintf("%g %g %g %g", box[0], box[1], box[2], box[3])}, nil
}

func (rw *rewriter) skip(what string) { rw.skipped[what] = true }

func (rw *rewriter) count(n int) {
	if rw.written += n; rw.written > maxNodes {
		panic(errTooBig)
	}
}

func (rw *rewriter) convertAll(nodes []*node, st style) []*node {
	var out []*node
	for _, n := range nodes {
		if n.name != "" {
			out = append(out, rw.convert(n, st)...)
		}
	}
	return out
}

// convert rewrites one element that is being drawn. st is the parent's style.
func (rw *rewriter) convert(n *node, st style) []*node {
	rw.count(1)
	if rw.depth++; rw.depth > maxDepth {
		panic(errTooBig)
	}
	defer func() { rw.depth-- }()

	switch n.name {
	case "defs", "style", "title", "desc", "metadata", "script", "symbol", "marker",
		"linearGradient", "radialGradient", "clipPath", "mask", "filter", "pattern":
		return nil // not drawn where they stand
	}

	attrs := rw.properties(n, &st)
	if attrs["display"] == "none" || attrs["visibility"] == "hidden" {
		return nil
	}
	for _, k := range []string{"clip-path", "mask", "filter"} {
		if v, ok := attrs[k]; ok {
			if v != "none" {
				rw.skip(k)
			}
			delete(attrs, k)
		}
	}

	switch n.name {
	case "g", "a", "switch":
		return []*node{{name: "g", attrs: attrs, children: rw.convertAll(n.children, st)}}
	case "svg":
		return []*node{{name: "svg", attrs: attrs, children: rw.convertAll(n.children, st)}}
	case "circle", "ellipse":
		return []*node{{name: n.name, attrs: attrs}}
	case "rect":
		rw.corners(attrs, st)
		return []*node{{name: n.name, attrs: attrs}}
	case "path", "line", "polyline", "polygon":
		segs := rw.lineShape(n.name, attrs, st)
		if len(segs) == 0 {
			return nil
		}
		return append([]*node{{name: "path", attrs: attrs}}, rw.markers(segs, attrs, st)...)
	case "text":
		return []*node{rw.text(n, attrs, st)}
	case "use":
		return rw.use(attrs, st)
	}
	rw.skip("<" + n.name + ">")
	return nil
}

// corners fills in a rectangle's corner radii: given only one, SVG uses it for
// both, and neither may be more than half the side.
func (rw *rewriter) corners(attrs map[string]string, st style) {
	rx := length(attrs["rx"], rw.viewW, st.fontSize, -1)
	ry := length(attrs["ry"], rw.viewH, st.fontSize, -1)
	if rx < 0 {
		rx = ry
	}
	if ry < 0 {
		ry = rx
	}
	delete(attrs, "rx")
	delete(attrs, "ry")
	if rx > 0 && ry > 0 {
		rx = math.Min(rx, length(attrs["width"], rw.viewW, st.fontSize, 0)/2)
		ry = math.Min(ry, length(attrs["height"], rw.viewH, st.fontSize, 0)/2)
		attrs["rx"], attrs["ry"] = fmt.Sprintf("%f", rx), fmt.Sprintf("%f", ry)
	}
}

// lineShape turns a path, line, polyline or polygon into path segments, and
// replaces its geometry attributes with the matching path data.
func (rw *rewriter) lineShape(name string, attrs map[string]string, st style) []segment {
	d := attrs["d"]
	switch name {
	case "line":
		d = fmt.Sprintf("M%f %f %f %f",
			length(attrs["x1"], rw.viewW, st.fontSize, 0), length(attrs["y1"], rw.viewH, st.fontSize, 0),
			length(attrs["x2"], rw.viewW, st.fontSize, 0), length(attrs["y2"], rw.viewH, st.fontSize, 0))
	case "polyline", "polygon":
		if d = "M" + attrs["points"]; name == "polygon" {
			d += "Z"
		}
	}
	for _, k := range []string{"x1", "y1", "x2", "y2", "points"} {
		delete(attrs, k)
	}
	segs, ok := parsePath(d)
	if !ok && strings.TrimSpace(strings.Trim(d, "MZ")) != "" {
		rw.skip("the rest of a malformed <" + name + ">")
	}
	attrs["d"] = pathData(segs)
	return segs
}

// use replaces a <use> element with a copy of what it refers to.
func (rw *rewriter) use(attrs map[string]string, st style) []*node {
	target := rw.ids[strings.TrimPrefix(attrs["href"], "#")]
	if target == nil || !strings.HasPrefix(attrs["href"], "#") {
		rw.skip("<use> of " + strconv.Quote(attrs["href"]))
		return nil
	}
	x, y := length(attrs["x"], rw.viewW, st.fontSize, 0), length(attrs["y"], rw.viewH, st.fontSize, 0)
	width, height := attrs["width"], attrs["height"]
	for _, k := range []string{"href", "x", "y", "width", "height"} {
		delete(attrs, k)
	}
	attrs["transform"] = strings.TrimSpace(fmt.Sprintf("%s translate(%g %g)", attrs["transform"], x, y))

	if target.name == "symbol" {
		// A symbol is a nested <svg> sized by the <use>.
		view := &node{name: "svg", attrs: map[string]string{}, children: target.children}
		for k, v := range target.attrs {
			view.attrs[k] = v
		}
		if width != "" {
			view.attrs["width"] = width
		}
		if height != "" {
			view.attrs["height"] = height
		}
		target = view
	}
	return []*node{{name: "g", attrs: attrs, children: rw.convert(target, st)}}
}

func (rw *rewriter) gradient(n *node) *node {
	out := &node{name: n.name, attrs: map[string]string{}}
	for k, v := range n.attrs {
		out.attrs[k] = v
	}
	for _, c := range n.children {
		if c.name == "stop" {
			st := initialStyle
			out.children = append(out.children, &node{name: "stop", attrs: rw.properties(c, &st)})
		}
	}
	return out
}

// -----------------------------------------------------------------------------
// Styles
// -----------------------------------------------------------------------------

var (
	cssCommentRE = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssRuleRE    = regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`)
	cssSimpleRE  = regexp.MustCompile(`^(\*|[.#]?[a-zA-Z_][\w-]*)$`)
	urlRE        = regexp.MustCompile(`^url\(\s*["']?#([^"')]+)["']?\s*\)`)
)

// parseCSS keeps the rules with a plain selector: a tag, .class, #id or *.
func (rw *rewriter) parseCSS(css string) {
	css = cssCommentRE.ReplaceAllString(css, "")
	for _, m := range cssRuleRE.FindAllStringSubmatch(css, -1) {
		for _, sel := range strings.Split(m[1], ",") {
			sel = strings.TrimSpace(sel)
			if !cssSimpleRE.MatchString(sel) {
				rw.skip("CSS rule " + strconv.Quote(sel))
				continue
			}
			if rw.css[sel] == nil {
				rw.css[sel] = map[string]string{}
			}
			declarations(m[2], rw.css[sel])
		}
	}
}

func declarations(css string, into map[string]string) {
	for _, d := range strings.Split(css, ";") {
		if k, v, ok := strings.Cut(d, ":"); ok {
			v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "!important"))
			into[strings.ToLower(strings.TrimSpace(k))] = v
		}
	}
}

// properties returns an element's attributes with its CSS applied on top, in
// a form oksvg accepts, and updates st with the ones the rewrite tracks.
func (rw *rewriter) properties(n *node, st *style) map[string]string {
	p := make(map[string]string, len(n.attrs))
	merge := func(from map[string]string) {
		for k, v := range from {
			p[k] = v
		}
	}
	merge(n.attrs)
	if len(rw.css) > 0 {
		merge(rw.css["*"])
		merge(rw.css[n.name])
		for _, class := range strings.Fields(n.attrs["class"]) {
			merge(rw.css["."+class])
		}
		if id := n.attrs["id"]; id != "" {
			merge(rw.css["#"+id])
		}
	}
	declarations(n.attrs["style"], p)
	delete(p, "style")
	delete(p, "class")

	for k, v := range p {
		if v == "inherit" || (k == "transform" && v == "none") {
			delete(p, k)
		}
	}
	st.update(p)

	delete(p, "color")
	for _, k := range []string{"fill", "stroke", "stop-color"} {
		v, ok := p[k]
		if !ok {
			continue
		}
		if m := urlRE.FindStringSubmatch(v); m != nil {
			target := rw.ids[m[1]]
			if target == nil || !strings.HasSuffix(target.name, "Gradient") {
				rw.skip(k + " " + strconv.Quote(v))
				p[k] = "none"
			} else {
				p[k] = "url(#" + m[1] + ")"
			}
			continue
		}
		switch strings.ToLower(v) {
		case "currentcolor":
			p[k] = st.color
		case "transparent":
			p[k] = "none"
		}
	}
	return p
}

func (st *style) update(p map[string]string) {
	// The font shorthand, such as "bold 14px sans-serif".
	if v, ok := p["font"]; ok {
		st.bold, st.italic = false, false
		for _, word := range strings.Fields(v) {
			switch {
			case word == "bold" || word == "italic" || (len(word) == 3 && strings.HasSuffix(word, "00")):
				st.setWeight(word)
				st.italic = st.italic || word == "italic"
			case word[0] >= '0' && word[0] <= '9' || word[0] == '.':
				size, _, _ := strings.Cut(word, "/")
				st.fontSize = length(size, st.fontSize, st.fontSize, st.fontSize)
			}
		}
		st.mono = isMono(v)
	}
	if v, ok := p["font-size"]; ok {
		st.fontSize = length(v, st.fontSize, st.fontSize, st.fontSize)
	}
	if v, ok := p["font-weight"]; ok {
		st.setWeight(v)
	}
	if v, ok := p["font-style"]; ok {
		st.italic = v == "italic" || v == "oblique"
	}
	if v, ok := p["font-family"]; ok {
		st.mono = isMono(v)
	}
	if v, ok := p["text-anchor"]; ok {
		st.anchor = v
	}
	for _, k := range []string{"dominant-baseline", "alignment-baseline"} {
		if v, ok := p[k]; ok {
			st.baseline = v
		}
	}
	if v, ok := p["stroke-width"]; ok {
		st.strokeWidth = length(v, 0, st.fontSize, st.strokeWidth)
	}
	if v, ok := p["color"]; ok && !strings.EqualFold(v, "currentColor") {
		st.color = v
	}
	if v, ok := p["marker"]; ok {
		st.markerStart, st.markerEnd = v, v
	}
	if v, ok := p["marker-start"]; ok {
		st.markerStart = v
	}
	if v, ok := p["marker-end"]; ok {
		st.markerEnd = v
	}
}

func (st *style) setWeight(v string) {
	switch v {
	case "bold", "bolder", "600", "700", "800", "900":
		st.bold = true
	case "normal", "lighter", "100", "200", "300", "400", "500":
		st.bold = false
	}
}

func isMono(family string) bool {
	f := strings.ToLower(family)
	return strings.Contains(f, "mono") || strings.Contains(f, "courier") ||
		strings.Contains(f, "consolas") || strings.Contains(f, "menlo")
}

var lengthRE = regexp.MustCompile(`^\s*([-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?)\s*([a-z%]*)`)

// length reads the first length in v, in pixels. ref is what 100% means and
// em is the font size. If v is not a length, fallback is returned.
func length(v string, ref, em, fallback float64) float64 {
	m := lengthRE.FindStringSubmatch(v)
	if m == nil {
		return fallback
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return fallback
	}
	switch m[2] {
	case "", "px":
		return f
	case "%":
		return f / 100 * ref
	case "em":
		return f * em
	case "rem":
		return f * 16
	case "ex", "ch":
		return f * em / 2
	case "pt":
		return f * 96 / 72
	case "pc":
		return f * 16
	case "in":
		return f * 96
	case "cm":
		return f * 96 / 2.54
	case "mm":
		return f * 96 / 25.4
	}
	return fallback
}

// -----------------------------------------------------------------------------
// Markers
// -----------------------------------------------------------------------------

// markers returns the shapes for the markers at the ends of a line.
func (rw *rewriter) markers(segs []segment, attrs map[string]string, st style) []*node {
	if v := attrs["marker-mid"]; v != "" && v != "none" {
		rw.skip("marker-mid")
	}
	start, end := rw.marker(st.markerStart), rw.marker(st.markerEnd)
	if start == nil && end == nil {
		return nil
	}

	first, last := subpaths(segs)
	var out []*node
	if start != nil {
		at := first[0]
		out = append(out, rw.placeMarker(start, at, direction(at, first[1:], 1), true, attrs["transform"], st))
	}
	if end != nil {
		at := last[len(last)-1]
		back := make([]point, 0, len(last))
		for i := len(last) - 2; i >= 0; i-- {
			back = append(back, last[i])
		}
		out = append(out, rw.placeMarker(end, at, direction(at, back, -1), false, attrs["transform"], st))
	}
	return out
}

func (rw *rewriter) marker(ref string) *node {
	m := urlRE.FindStringSubmatch(ref)
	if m == nil {
		return nil
	}
	if n := rw.ids[m[1]]; n != nil && n.name == "marker" {
		return n
	}
	return nil
}

// direction is the angle in degrees from at to the nearest different point.
// sign is -1 if the points run backwards.
func direction(at point, points []point, sign float64) float64 {
	for _, p := range points {
		if p != at {
			return math.Atan2(sign*(p.y-at.y), sign*(p.x-at.x)) * 180 / math.Pi
		}
	}
	return 0
}

func (rw *rewriter) placeMarker(m *node, at point, angle float64, start bool, transform string, line style) *node {
	switch orient := m.attrs["orient"]; orient {
	case "auto":
	case "auto-start-reverse":
		if start {
			angle += 180
		}
	default:
		angle = length(orient, 0, 0, 0)
	}
	scale := 1.0
	if m.attrs["markerUnits"] != "userSpaceOnUse" {
		scale = line.strokeWidth
	}
	if box, err := oksvg.ReadFloatList(m.attrs["viewBox"]); err == nil && len(box) == 4 && box[2] > 0 && box[3] > 0 {
		scale *= math.Min(length(m.attrs["markerWidth"], 0, 0, 3)/box[2], length(m.attrs["markerHeight"], 0, 0, 3)/box[3])
	}

	st := initialStyle
	attrs := rw.properties(m, &st)
	out := map[string]string{
		// A marker takes nothing from the line it sits on, nor from the group
		// around it, so start from SVG's defaults.
		"fill": "black", "stroke": "none", "stroke-width": "1",
		"transform": strings.TrimSpace(fmt.Sprintf("%s translate(%f %f) rotate(%f) scale(%f) translate(%f %f)",
			transform, at.x, at.y, angle, scale,
			-length(m.attrs["refX"], 0, 0, 0), -length(m.attrs["refY"], 0, 0, 0))),
	}
	for _, k := range []string{"fill", "stroke", "stroke-width", "opacity", "fill-opacity", "stroke-opacity", "stroke-linecap", "stroke-linejoin"} {
		if v, ok := attrs[k]; ok {
			out[k] = v
		}
	}
	return &node{name: "g", attrs: out, children: rw.convertAll(m.children, st)}
}

// -----------------------------------------------------------------------------
// Output
// -----------------------------------------------------------------------------

func (n *node) write(buf *bytes.Buffer) {
	keys := make([]string, 0, len(n.attrs))
	for k := range n.attrs {
		keys = append(keys, k)
	}
	// href comes first: on a gradient, oksvg lets it overwrite what came before.
	sort.Slice(keys, func(a, b int) bool {
		if (keys[a] == "href") != (keys[b] == "href") {
			return keys[a] == "href"
		}
		return keys[a] < keys[b]
	})
	buf.WriteString("<" + n.name)
	for _, k := range keys {
		buf.WriteString(" " + k + `="`)
		_ = xml.EscapeText(buf, []byte(n.attrs[k])) // a bytes.Buffer never fails
		buf.WriteString(`"`)
	}
	buf.WriteString(">")
	for _, c := range n.children {
		c.write(buf)
	}
	buf.WriteString("</" + n.name + ">")
}
