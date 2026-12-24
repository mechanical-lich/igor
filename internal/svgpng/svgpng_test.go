package svgpng

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func draw(t *testing.T, svg string, scale float64) (image.Image, []string) {
	t.Helper()
	img, err := Convert(context.Background(), svg, scale)
	if err != nil {
		t.Fatalf("%v\n%s", err, svg)
	}
	decoded, err := png.Decode(bytes.NewReader(img.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if b := decoded.Bounds(); b.Dx() != img.Width || b.Dy() != img.Height {
		t.Errorf("reported %dx%d, image is %v", img.Width, img.Height, b)
	}
	return decoded, img.Skipped
}

// inked returns the box around every pixel that is mostly opaque.
func inked(img image.Image) image.Rectangle {
	var box image.Rectangle
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a > 0x8000 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return box
}

func near(a, b image.Rectangle, by int) bool {
	d := func(x, y int) bool { return x-y <= by && y-x <= by }
	return d(a.Min.X, b.Min.X) && d(a.Min.Y, b.Min.Y) && d(a.Max.X, b.Max.X) && d(a.Max.Y, b.Max.Y)
}

func TestSize(t *testing.T) {
	for _, tc := range []struct {
		attrs string
		scale float64
		w, h  int
	}{
		{`width="30" height="20"`, 1, 30, 20},
		{`viewBox="0 0 30 20"`, 2, 60, 40},
		{`viewBox="0 0 30 20" width="60"`, 1, 60, 40},
		{`viewBox="0 0 30 20" width="100%"`, 1, 30, 20},
		{`viewBox="0 0 10 10" width="1in" height="48pt"`, 1, 96, 64},
	} {
		img, _ := draw(t, `<svg `+tc.attrs+`/>`, tc.scale)
		if b := img.Bounds(); b.Dx() != tc.w || b.Dy() != tc.h {
			t.Errorf("%s at %g: got %dx%d, want %dx%d", tc.attrs, tc.scale, b.Dx(), b.Dy(), tc.w, tc.h)
		}
	}
}

func TestShapes(t *testing.T) {
	const open = `<svg viewBox="0 0 100 100">`
	for name, tc := range map[string]struct {
		svg  string
		want image.Rectangle
	}{
		"offset view box":            {`<svg viewBox="50 50 100 100"><rect x="60" y="70" width="10" height="20"/></svg>`, image.Rect(10, 20, 20, 40)},
		"nested scale widens stroke": {open + `<g transform="scale(10)"><path d="M1 5H9" stroke="red" stroke-width="2"/></g></svg>`, image.Rect(10, 40, 90, 60)},
		"arc across its diameter":    {open + `<path d="M0,50 A49.96,5.04 0 0 0 99.92,50"/></svg>`, image.Rect(0, 50, 100, 55)},
		"arc flags without spaces":   {open + `<path d="M10 50a40 40 0 0180 0z"/></svg>`, image.Rect(10, 10, 90, 50)},
		"use of a symbol":            {open + `<symbol id="s" viewBox="0 0 1 1"><rect width="1" height="1"/></symbol><use href="#s" x="20" y="30" width="40" height="40"/></svg>`, image.Rect(20, 30, 60, 70)},
		"marker":                     {open + `<marker id="m" viewBox="0 0 10 10" refX="0" refY="5" markerWidth="10" markerHeight="10" orient="auto"><rect width="10" height="10"/></marker><path d="M50 10V50" fill="none" stroke="red" stroke-width="2" marker-end="url(#m)"/></svg>`, image.Rect(40, 10, 60, 70)},
		"hidden":                     {open + `<rect width="9" height="9" style="display:none"/><rect width="9" height="9" visibility="hidden"/></svg>`, image.Rectangle{}},
	} {
		img, skipped := draw(t, tc.svg, 1)
		if got := inked(img); !near(got, tc.want, 1) {
			t.Errorf("%s: drew %v, want %v", name, got, tc.want)
		}
		if len(skipped) > 0 {
			t.Errorf("%s: skipped %v", name, skipped)
		}
	}
}

func TestStyles(t *testing.T) {
	img, skipped := draw(t, `<svg viewBox="0 0 50 10" color="#00f">
		<style>/* note */ rect { fill: red } .a, .b { fill: #0f0 } #c { fill: currentColor }</style>
		<rect width="10" height="10"/>
		<rect x="10" width="10" height="10" class="z a" fill="black"/>
		<rect x="20" width="10" height="10" id="c"/>
		<rect x="30" width="10" height="10" class="a" style="fill: white"/>
		<rect x="40" width="10" height="10" style="fill: url(#g)"/>
		<linearGradient id="g"><stop stop-color="red"/><stop offset="1" stop-color="red"/></linearGradient>
	</svg>`, 1)
	for i, want := range []color.NRGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 255, 255}, {255, 0, 0, 255}} {
		if got := color.NRGBAModel.Convert(img.At(i*10+5, 5)); got != want {
			t.Errorf("square %d: got %v, want %v", i, got, want)
		}
	}
	if len(skipped) > 0 {
		t.Errorf("skipped %v", skipped)
	}
}

func TestText(t *testing.T) {
	box := func(text string) image.Rectangle {
		img, _ := draw(t, `<svg viewBox="0 0 200 100">`+text+`</svg>`, 1)
		return inked(img)
	}
	start := box(`<text x="100" y="50" font-size="20">HHHH</text>`)
	if start.Min.X < 100 || start.Min.X > 104 || start.Max.Y != 50 {
		t.Errorf("start-aligned text drawn at %v", start)
	}
	end := box(`<text x="100" y="50" font-size="20" text-anchor="end">HHHH</text>`)
	if end.Max.X > 100 || end.Max.X < 96 {
		t.Errorf("end-aligned text drawn at %v", end)
	}
	// Spans are aligned together, and white space around them collapses.
	middle := box(`<g style="font: 20px sans-serif; text-anchor: middle; dominant-baseline: central"><text x="100" y="50">
		HH<tspan font-weight="bold">HH</tspan>
	</text></g>`)
	if c := (middle.Min.X + middle.Max.X) / 2; c < 98 || c > 102 {
		t.Errorf("middle-aligned text is centred on x=%d", c)
	}
	if c := (middle.Min.Y + middle.Max.Y) / 2; c < 48 || c > 52 {
		t.Errorf("middle-aligned text is centred on y=%d", c)
	}
	lines := box(`<text font-size="20"><tspan x="10" y="30">H</tspan><tspan x="10" dy="2em">H</tspan></text>`)
	if lines.Max.Y != 70 || lines.Max.X > 30 {
		t.Errorf("two lines drawn at %v", lines)
	}
}

func TestSkippedPartsAreReported(t *testing.T) {
	_, skipped := draw(t, `<svg viewBox="0 0 9 9">
		<metadata/><title>x</title>
		<style>g > rect { fill: red }</style>
		<image href="http://example.com/a.png"/>
		<rect width="1" height="1" filter="url(#f)" fill="url(#nope)"/>
		<path d="M0 0L5 5 oops"/>
		<text>日</text>
	</svg>`, 1)
	want := []string{`<image>`, `CSS rule "g > rect"`, `character "日" (not in the built-in font)`, `fill "url(#nope)"`, `filter`, `the rest of a malformed <path>`}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("got  %q\nwant %q", skipped, want)
	}
}

func TestBadInput(t *testing.T) {
	bomb := `<svg viewBox="0 0 9 9"><g id="a0"><rect width="1" height="1"/></g>`
	for i := 1; i < 30; i++ {
		id, prev := string(rune('a'+i)), string(rune('a'+i-1))
		if i == 1 {
			prev = "a0"
		}
		bomb += `<g id="` + id + `"><use href="#` + prev + `"/><use href="#` + prev + `"/></g>`
	}
	for name, svg := range map[string]string{
		"empty":         ``,
		"not XML":       `hello`,
		"not SVG":       `<html/>`,
		"unclosed":      `<svg viewBox="0 0 9 9"><g>`,
		"no size":       `<svg><rect/></svg>`,
		"bad view box":  `<svg viewBox="0 0 -1 9"/>`,
		"huge":          `<svg viewBox="0 0 1e9 1e9"/>`,
		"bad colour":    `<svg viewBox="0 0 9 9"><rect fill="blurple" width="1" height="1"/></svg>`,
		"use cycle":     `<svg viewBox="0 0 9 9"><g id="a"><use href="#a"/></g></svg>`,
		"use bomb":      bomb + `</svg>`,
		"deep nesting":  `<svg viewBox="0 0 9 9">` + strings.Repeat("<g>", 5000) + strings.Repeat("</g>", 5000) + `</svg>`,
		"infinite size": `<svg width="1e999" height="1"/>`,
	} {
		if _, err := Convert(context.Background(), svg, 1); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	for _, scale := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, err := Convert(context.Background(), `<svg viewBox="0 0 9 9"/>`, scale); err == nil {
			t.Errorf("scale %v: no error", scale)
		}
	}
}

func TestStopsWithContext(t *testing.T) {
	var svg strings.Builder
	svg.WriteString(`<svg viewBox="0 0 2000 2000">`)
	for range 50_000 {
		svg.WriteString(`<circle cx="1000" cy="1000" r="900"/>`)
	}
	svg.WriteString(`</svg>`)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := Convert(ctx, svg.String(), 1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v to stop", d)
	}
}

func FuzzConvert(f *testing.F) {
	f.Add(`<svg viewBox="0 0 9 9"><path d="M0 0a1 1 0 01.5.5zm1 1t4 4" stroke="red" stroke-dasharray="0.0001"/><text x="1" dy="1em">a<tspan x="3">b</tspan></text></svg>`)
	f.Add(`<svg width="20" height="9"><marker id="m" orient="auto"><path d="M0 0h1"/></marker><polyline points="1,1 2,2" marker-end="url(#m)"/><use href="#m"/></svg>`)
	f.Fuzz(func(t *testing.T, svg string) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = Convert(ctx, svg, 1)
	})
}
