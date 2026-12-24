// Package svgpng draws SVG documents as PNG images, in pure Go.
//
// The drawing itself is done by oksvg, which handles shapes, transforms and
// gradients but ignores text alignment and weight, markers (arrowheads), and
// most CSS. So the document is first rewritten into the part of SVG that oksvg
// does well: styles become attributes, text becomes glyph outlines, and markers
// and <use> references become ordinary shapes. Whatever still cannot be drawn
// is left out and named in Image.Skipped, never dropped silently.
//
// Nothing here reads files or the network. Links to external images in an SVG
// are not followed.
package svgpng

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

// maxPixels bounds the memory one image can take, at 4 bytes per pixel.
const maxPixels = 25_000_000

// Image is a finished conversion.
type Image struct {
	PNG           []byte
	Width, Height int
	// Skipped names the parts of the SVG that were not drawn.
	Skipped []string
}

// Convert draws svg at scale times its natural size. The background stays
// transparent unless the SVG draws one. It stops early if ctx ends.
func Convert(ctx context.Context, svg string, scale float64) (img *Image, err error) {
	// The SVG may come from anywhere, so a bug in the drawing libraries must
	// not take igor down.
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("could not draw the SVG: %v", r)
		}
	}()

	if !(scale > 0) || math.IsInf(scale, 0) {
		return nil, errors.New("scale must be greater than 0")
	}
	doc, err := rewrite(svg)
	if err != nil {
		return nil, err
	}
	fw, fh := math.Round(doc.width*scale), math.Round(doc.height*scale)
	if fw < 1 || fh < 1 {
		return nil, errors.New("the image would be smaller than one pixel; use a larger scale")
	}
	if fw*fh > maxPixels {
		return nil, fmt.Errorf("the image would be %.0fx%.0f pixels, over the limit of %d in total; use a smaller scale", fw, fh, maxPixels)
	}
	w, h := int(fw), int(fh)

	icon, err := oksvg.ReadIconStream(bytes.NewReader(doc.xml), oksvg.StrictErrorMode)
	if err != nil {
		return nil, fmt.Errorf("could not read the SVG: %w", err)
	}

	// Fit the view box inside the image and centre it, as a browser does.
	fit := math.Min(fw/icon.ViewBox.W, fh/icon.ViewBox.H)
	tw, th := icon.ViewBox.W*fit, icon.ViewBox.H*fit
	// oksvg only scales line widths with the drawing when the x and y scales
	// differ, so make them differ by an amount too small to see.
	icon.SetTarget((fw-tw)/2, (fh-th)/2, tw*(1+1e-6), th)

	canvas := image.NewRGBA(image.Rect(0, 0, w, h))
	dasher := rasterx.NewDasher(w, h, rasterx.NewScannerGV(w, h, canvas, canvas.Bounds()))
	for i := range icon.SVGPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := &icon.SVGPaths[i]
		if tooFine(p.Dash) {
			p.Dash = nil
		}
		p.DrawTransformed(dasher, 1, icon.Transform)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return &Image{PNG: buf.Bytes(), Width: w, Height: h, Skipped: doc.skipped}, nil
}

// tooFine reports a dash pattern so short that it would look solid, and that
// could keep the dasher busy more or less for ever.
func tooFine(dash []float64) bool {
	sum := 0.0
	for _, d := range dash {
		sum += d
	}
	return sum < 0.1
}
