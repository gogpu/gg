// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

//go:build !nogpu

package gpu

import (
	"testing"

	"github.com/gogpu/gg"
	"github.com/gogpu/gg/scene"
)

// twoCirclePath appends two disjoint circles (cubic approximation) to p.
func twoCirclePath(p *gg.Path, cx1, cx2, cy, r float64) {
	const k = 0.5522847498
	d := r * k
	for _, cx := range []float64{cx1, cx2} {
		p.MoveTo(cx+r, cy)
		p.CubicTo(cx+r, cy+d, cx+d, cy+r, cx, cy+r)
		p.CubicTo(cx-d, cy+r, cx-r, cy+d, cx-r, cy)
		p.CubicTo(cx-r, cy-d, cx-d, cy-r, cx, cy-r)
		p.CubicTo(cx+d, cy-r, cx+r, cy-d, cx+r, cy)
		p.Close()
	}
}

// rasterizeCoverage runs a CoverageFiller over the given path and returns the
// per-pixel coverage map. A pixel's coverage is the maximum value reported by
// the filler (the fillers visit each pixel at most once per fill).
func rasterizeCoverage(t *testing.T, f gg.CoverageFiller, p *gg.Path, w, h int, rule gg.FillRule) []uint8 {
	t.Helper()
	cov := make([]uint8, w*h)
	f.FillCoverage(p, w, h, rule, nil, func(x, y int, c uint8) {
		if x < 0 || x >= w || y < 0 || y >= h {
			return
		}
		idx := y*w + x
		if c > cov[idx] {
			cov[idx] = c
		}
	})
	return cov
}

// countInkRuns counts contiguous horizontally-inked runs on row y.
func countInkRuns(cov []uint8, w, y int) int {
	runs := 0
	inInk := false
	for x := 0; x < w; x++ {
		isInk := cov[y*w+x] > 0
		if isInk && !inInk {
			runs++
		}
		inInk = isInk
	}
	return runs
}

// TestCoverageFillerDisjointContoursNonZero guards the NonZero winding bug that
// made multi-contour paths render as one solid blob through the tile-based
// CoverageFillers (SparseStrips and TileCompute).
//
// Root cause: NewLineSegment normalized each segment to Y0<=Y1 and negated the
// winding at the same time. Flattening already encodes the direction in the
// winding, so the double negation left every segment with winding +1. A closed
// contour then never summed to zero and the winding prefix sum accumulated
// across contours, filling the space between them.
//
// The two circles are disjoint, so row y=50 must contain exactly two ink runs
// and the gap between them must be empty.
func TestCoverageFillerDisjointContoursNonZero(t *testing.T) {
	const (
		w, h = 200, 100
		cy   = 50.0
		r    = 25.0
		cx1  = 50.0
		cx2  = 150.0
		rowY = 50
		gapX = 100
		in1X = 50
		in2X = 150
	)

	fillers := []struct {
		name string
		f    gg.CoverageFiller
	}{
		{"SparseStrips", &SparseStripsFiller{}},
		{"TileCompute", &TileComputeFiller{}},
	}

	for _, tc := range fillers {
		t.Run(tc.name, func(t *testing.T) {
			p := gg.NewPath()
			twoCirclePath(p, cx1, cx2, cy, r)

			cov := rasterizeCoverage(t, tc.f, p, w, h, gg.FillRuleNonZero)

			if got := cov[rowY*w+in1X]; got == 0 {
				t.Errorf("inside first circle (x=%d,y=%d): coverage = 0, want > 0", in1X, rowY)
			}
			if got := cov[rowY*w+in2X]; got == 0 {
				t.Errorf("inside second circle (x=%d,y=%d): coverage = 0, want > 0", in2X, rowY)
			}
			if got := cov[rowY*w+gapX]; got != 0 {
				t.Errorf("gap between circles (x=%d,y=%d): coverage = %d, want 0 (winding must return to zero)", gapX, rowY, got)
			}
			// The circles' extreme-right tangent points lie exactly on the pixel
			// boundary at x = cx + r, so that column is outside both circles.
			for _, outX := range []int{int(cx1 + r), int(cx2 + r)} {
				if got := cov[rowY*w+outX]; got != 0 {
					t.Errorf("outside circle right tangent (x=%d,y=%d): coverage = %d, want 0", outX, rowY, got)
				}
			}
			if runs := countInkRuns(cov, w, rowY); runs != 2 {
				t.Errorf("ink runs at y=%d = %d, want 2 (two disjoint circles)", rowY, runs)
			}
		})

		// EvenOdd is unaffected by the winding sign accumulation and must keep
		// rendering two disjoint circles (never a single merged blob).
		t.Run(tc.name+"_EvenOdd", func(t *testing.T) {
			p := gg.NewPath()
			twoCirclePath(p, cx1, cx2, cy, r)

			cov := rasterizeCoverage(t, tc.f, p, w, h, gg.FillRuleEvenOdd)

			if got := cov[rowY*w+gapX]; got != 0 {
				t.Errorf("gap between circles (EvenOdd, x=%d,y=%d): coverage = %d, want 0", gapX, rowY, got)
			}
			// The extreme-right column of each circle sits in a tile that also
			// carries a winding delta from the circle's left side; a doubled delta
			// left a hole inside the circle and a sliver outside it (P2-RAST-016).
			for _, outX := range []int{int(cx1 + r), int(cx2 + r)} {
				if got := cov[rowY*w+outX]; got != 0 {
					t.Errorf("outside circle right tangent (EvenOdd, x=%d,y=%d): coverage = %d, want 0", outX, rowY, got)
				}
			}
			for _, inX := range []int{int(cx1+r) - 1, int(cx2+r) - 1} {
				if got := cov[rowY*w+inX]; got < 200 {
					t.Errorf("inside circle rightmost column (EvenOdd, x=%d,y=%d): coverage = %d, want >= 200", inX, rowY, got)
				}
			}
			if runs := countInkRuns(cov, w, rowY); runs != 2 {
				t.Errorf("EvenOdd ink runs at y=%d = %d, want 2 (two disjoint circles, no slivers)", rowY, runs)
			}
		})
	}
}

// TestSparseStripsStripEvenOddNoSlivers guards the same winding double-count on
// the strip renderer path (SparseStripsRasterizer.RasterizeToStrips): RenderTiles
// carried the same windingDelta addition into the tile winding as FineRasterizer
// did, so each circle's rightmost tile lost its inside pixels (EvenOdd parity
// hole) and picked up an outside sliver at the tangent column (P2-RAST-016).
func TestSparseStripsStripEvenOddNoSlivers(t *testing.T) {
	const (
		w, h = 200, 100
		cy   = 50.0
		r    = 25.0
		cx1  = 50.0
		cx2  = 150.0
		rowY = 50
	)
	p := gg.NewPath()
	twoCirclePath(p, cx1, cx2, cy, r)

	for _, tc := range []struct {
		name string
		rule scene.FillStyle
	}{
		{"EvenOdd", scene.FillEvenOdd},
		{"NonZero", scene.FillNonZero},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig(w, h)
			cfg.FillRule = tc.rule
			ssr := NewSparseStripsRasterizer(cfg)
			ssr.RasterizeToStrips(convertGGToScenePath(p), scene.IdentityAffine(), FlattenTolerance)

			buf := make([]uint8, w*h*4)
			ssr.RenderStripsToBuffer(buf, w*4, [4]uint8{255, 255, 255, 255})
			alpha := func(x, y int) uint8 { return buf[(y*w+x)*4+3] }

			if a := alpha(100, rowY); a != 0 {
				t.Errorf("gap between circles (x=100,y=%d): alpha=%d, want 0", rowY, a)
			}
			for _, outX := range []int{int(cx1 + r), int(cx2 + r)} {
				if a := alpha(outX, rowY); a != 0 {
					t.Errorf("outside circle right tangent (x=%d,y=%d): alpha=%d, want 0", outX, rowY, a)
				}
			}
			for _, inX := range []int{int(cx1+r) - 1, int(cx2+r) - 1} {
				if a := alpha(inX, rowY); a < 200 {
					t.Errorf("inside circle rightmost column (x=%d,y=%d): alpha=%d, want >= 200", inX, rowY, a)
				}
			}
			runs := 0
			inInk := false
			for x := 0; x < w; x++ {
				ink := alpha(x, rowY) > 0
				if ink && !inInk {
					runs++
				}
				inInk = ink
			}
			if runs != 2 {
				t.Errorf("strip ink runs at y=%d = %d, want 2 (two disjoint circles, no slivers)", rowY, runs)
			}
		})
	}
}
