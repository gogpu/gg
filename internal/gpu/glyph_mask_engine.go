//go:build !nogpu

package gpu

import (
	"fmt"
	"math"
	"os"
	"sync"

	"github.com/gogpu/gg"
	"github.com/gogpu/gg/text"
	"github.com/gogpu/gputypes"
	"github.com/gogpu/wgpu"
)

// GlyphMaskEngine manages the CPU-rasterized glyph mask atlas and produces
// GPU-ready GlyphMaskBatch data for Tier 6 rendering. It bridges the text
// shaping infrastructure (Face, Glyph) with the GPU glyph mask pipeline
// (GlyphMaskBatch, GlyphMaskQuad).
//
// Usage flow:
//  1. Call LayoutText to convert a string into a GlyphMaskBatch (shapes glyphs,
//     rasterizes missing glyphs into the R8 atlas, builds quads).
//  2. Before rendering, call SyncAtlasTextures to upload dirty atlas pages
//     to GPU textures.
//  3. Pass the resulting GlyphMaskBatch slice to RenderFrame.
//
// GlyphMaskEngine is safe for concurrent use.
type GlyphMaskEngine struct {
	mu sync.Mutex

	atlas      *text.GlyphMaskAtlas
	rasterizer *text.GlyphMaskRasterizer

	// LCD subpixel rendering configuration.
	lcdLayout text.LCDLayout
	lcdFilter text.LCDFilter

	// GPU textures for atlas pages. Index matches atlas page index.
	pageTextures []*wgpu.Texture
	pageViews    []*wgpu.TextureView
}

// NewGlyphMaskEngine creates a new glyph mask engine with the default atlas
// configuration. LCD subpixel rendering is disabled by default (LCDLayoutNone).
func NewGlyphMaskEngine() *GlyphMaskEngine {
	return &GlyphMaskEngine{
		atlas:      text.NewGlyphMaskAtlasDefault(),
		rasterizer: text.NewGlyphMaskRasterizer(),
		lcdLayout:  text.LCDLayoutNone,
		lcdFilter:  text.DefaultLCDFilter(),
	}
}

// SetLCDLayout records the requested LCD subpixel layout. Production GPU
// routing currently downgrades it to grayscale because WebGPU lacks exact
// per-channel destination blending.
func (e *GlyphMaskEngine) SetLCDLayout(layout text.LCDLayout) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lcdLayout != layout {
		e.lcdLayout = layout
		// Clear atlas: existing masks were rasterized for different layout.
		e.atlas.Clear()
	}
}

// SetLCDFilter sets the LCD FIR filter for ClearType fringe reduction.
func (e *GlyphMaskEngine) SetLCDFilter(filter text.LCDFilter) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lcdFilter == filter {
		return
	}
	e.lcdFilter = filter
	// Filter weights affect rasterized LCD masks. The force-LCD debug path can
	// populate these entries even while production routing stays grayscale.
	e.atlas.Clear()
}

// LCDLayout returns the current LCD subpixel layout.
func (e *GlyphMaskEngine) LCDLayout() text.LCDLayout {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lcdLayout
}

// LayoutText converts a text string with font face into a GPU-ready
// GlyphMaskBatch. The text is shaped into glyphs, each glyph is rasterized
// (or retrieved from cache) into the R8 alpha atlas, and GlyphMaskQuads are
// produced with screen-space positions and atlas UV coordinates.
//
// Parameters:
//   - face: font face (provides glyph iteration and metrics)
//   - s: the string to render
//   - x, y: baseline origin in user-space coordinates
//   - color: text color as gg.RGBA
//   - viewportW, viewportH: viewport dimensions for building the ortho projection
//   - matrix: the context's current transformation matrix (CTM)
//   - deviceScale: DPI scale factor (e.g., 2.0 on Retina)
//
// The returned GlyphMaskBatch contains quads in user-space coordinates. The
// Transform field is set to CTM x ortho_projection so the vertex shader
// transforms positions from user space to clip space.
func (e *GlyphMaskEngine) LayoutText(
	face text.Face,
	s string,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
) (GlyphMaskBatch, error) {
	if face == nil || s == "" {
		return GlyphMaskBatch{}, nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	fontSize := face.Size() * deviceScale
	if fontSize <= 0 {
		fontSize = face.Size()
	}
	if runs, ok := fallbackFontRuns(face, s); ok {
		if !fontRunsHaveSources(runs) {
			return GlyphMaskBatch{}, fmt.Errorf("glyph mask: fallback face has no FontSource")
		}
		return e.layoutMultiFaceText(runs, x, y, color, matrix, deviceScale, false), nil
	}
	fontSource := face.Source()
	if fontSource == nil {
		return GlyphMaskBatch{}, fmt.Errorf("glyph mask: face has no FontSource (MultiFace requires ADR-065)")
	}
	fontID := computeGlyphMaskFontID(fontSource)
	parsed := fontSource.Parsed()

	// Detect CJK script from first rune (ADR-027). CJK text uses reduced
	// hinting to avoid stroke collapse on dense parallel strokes.
	isCJK := false
	for _, r := range s {
		isCJK = text.IsCJKRune(r)
		break
	}
	hinting := selectGlyphMaskHinting(fontSize, matrix, isCJK, deviceScale)

	useLCD := e.lcdLayout != text.LCDLayoutNone && selectGlyphMaskLCD(fontSize, matrix)
	lcdLayout := e.lcdLayout
	lcdFilter := e.lcdFilter

	premul := color.Premultiply()
	batchColor := [4]float32{
		float32(premul.R), float32(premul.G),
		float32(premul.B), float32(premul.A),
	}

	var shaped []text.ShapedGlyph
	for glyph := range face.Glyphs(s) {
		shaped = append(shaped, text.ShapedGlyph{GID: glyph.GID, X: glyph.X, Y: glyph.Y, IsCJK: text.IsCJKRune(glyph.Rune)})
	}

	return e.layoutGlyphs(shaped, x, y, fontSize, fontID, parsed, hinting, useLCD, lcdLayout, face.Variations(), &lcdFilter, batchColor, matrix, deviceScale, isCJK, false), nil
}

// LayoutTextAliased converts a text string into a GlyphMaskBatch with binary
// (aliased) rasterization. Same pipeline as LayoutText but uses NoAAFiller
// (0/255 only) instead of AnalyticFiller (256-level AA). The aliased flag
// also sets GlyphMaskFlagAliased in the cache key so aliased and AA masks
// are cached separately.
//
// This implements Skia's SkFont::Edging::kAlias behavior for the Tier 6
// glyph mask pipeline.
func (e *GlyphMaskEngine) LayoutTextAliased(
	face text.Face,
	s string,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
) (GlyphMaskBatch, error) {
	if face == nil || s == "" {
		return GlyphMaskBatch{}, nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	fontSize := face.Size() * deviceScale
	if fontSize <= 0 {
		fontSize = face.Size()
	}
	if runs, ok := fallbackFontRuns(face, s); ok {
		if !fontRunsHaveSources(runs) {
			return GlyphMaskBatch{}, fmt.Errorf("glyph mask aliased: fallback face has no FontSource")
		}
		return e.layoutMultiFaceText(runs, x, y, color, matrix, deviceScale, true), nil
	}
	fontSource := face.Source()
	if fontSource == nil {
		return GlyphMaskBatch{}, fmt.Errorf("glyph mask aliased: face has no FontSource (MultiFace requires ADR-065)")
	}
	fontID := computeGlyphMaskFontID(fontSource)
	parsed := fontSource.Parsed()

	isCJK := false
	for _, r := range s {
		isCJK = text.IsCJKRune(r)
		break
	}
	hinting := selectGlyphMaskHinting(fontSize, matrix, isCJK, deviceScale)

	// Aliased text never uses LCD subpixel rendering — binary coverage
	// is incompatible with 3x horizontal oversampling.
	useLCD := false

	premul := color.Premultiply()
	batchColor := [4]float32{
		float32(premul.R), float32(premul.G),
		float32(premul.B), float32(premul.A),
	}

	var shaped []text.ShapedGlyph
	for glyph := range face.Glyphs(s) {
		shaped = append(shaped, text.ShapedGlyph{GID: glyph.GID, X: glyph.X, Y: glyph.Y, IsCJK: text.IsCJKRune(glyph.Rune)})
	}

	lcdLayout := text.LCDLayoutNone
	var lcdFilter text.LCDFilter
	return e.layoutGlyphs(shaped, x, y, fontSize, fontID, parsed, hinting, useLCD, lcdLayout, face.Variations(), &lcdFilter, batchColor, matrix, deviceScale, isCJK, true), nil
}

// LayoutShapedGlyphs lays out pre-shaped glyphs into a GlyphMaskBatch.
// Same as LayoutText but skips shaping — uses stored glyph IDs and positions.
// This implements the ADR-022 "shape once" guarantee for the GPU scene path.
// isCJK indicates whether the text contains CJK characters (ADR-027).
func (e *GlyphMaskEngine) LayoutShapedGlyphs(
	face text.Face,
	glyphs []text.ShapedGlyph,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
) (GlyphMaskBatch, error) {
	return e.layoutShapedGlyphs(face, glyphs, x, y, color, matrix, deviceScale, isCJK, false)
}

// LayoutShapedGlyphsAliased lays out pre-shaped glyphs using binary coverage.
// It preserves the supplied glyph IDs and positions while disabling LCD masks
// and separating the aliased atlas entries from anti-aliased entries.
func (e *GlyphMaskEngine) LayoutShapedGlyphsAliased(
	face text.Face,
	glyphs []text.ShapedGlyph,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
) (GlyphMaskBatch, error) {
	return e.layoutShapedGlyphs(face, glyphs, x, y, color, matrix, deviceScale, isCJK, true)
}

func (e *GlyphMaskEngine) layoutShapedGlyphs(
	face text.Face,
	glyphs []text.ShapedGlyph,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
	aliased bool,
) (GlyphMaskBatch, error) {
	if face == nil || len(glyphs) == 0 {
		return GlyphMaskBatch{}, nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	fontSize := face.Size() * deviceScale
	if fontSize <= 0 {
		fontSize = face.Size()
	}
	fontSource := face.Source()
	if fontSource == nil {
		return e.layoutFallbackShapedGlyphs(face, glyphs, x, y, color, matrix, deviceScale, isCJK, aliased)
	}
	fontID := computeGlyphMaskFontID(fontSource)
	parsed := fontSource.Parsed()
	hinting := selectGlyphMaskHinting(fontSize, matrix, isCJK, deviceScale)
	useLCD := !aliased && e.lcdLayout != text.LCDLayoutNone && selectGlyphMaskLCD(fontSize, matrix)

	premul := color.Premultiply()
	batchColor := [4]float32{
		float32(premul.R), float32(premul.G),
		float32(premul.B), float32(premul.A),
	}

	lcdLayout := e.lcdLayout
	lcdFilter := e.lcdFilter
	if aliased {
		lcdLayout = text.LCDLayoutNone
		lcdFilter = text.LCDFilter{}
	}
	return e.layoutGlyphs(glyphs, x, y, fontSize, fontID, parsed, hinting, useLCD, lcdLayout, face.Variations(), &lcdFilter, batchColor, matrix, deviceScale, isCJK, aliased), nil
}

type fontRunProvider interface {
	FontRuns(string) []text.FontRun
}

func fallbackFontRuns(face text.Face, s string) ([]text.FontRun, bool) {
	if face.Source() != nil {
		return nil, false
	}
	provider, ok := face.(fontRunProvider)
	if !ok {
		return nil, false
	}
	return provider.FontRuns(s), true
}

func fontRunsHaveSources(runs []text.FontRun) bool {
	for _, run := range runs {
		if run.Face == nil || run.Face.Source() == nil {
			return false
		}
	}
	return true
}

func (e *GlyphMaskEngine) layoutFallbackShapedGlyphs(
	face text.Face,
	glyphs []text.ShapedGlyph,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
	aliased bool,
) (GlyphMaskBatch, error) {
	if _, ok := face.(fontRunProvider); !ok {
		return GlyphMaskBatch{}, fmt.Errorf("glyph mask shaped: face has no FontSource (MultiFace requires ADR-065)")
	}
	var defaultFace text.Face
	if multi, ok := face.(*text.MultiFace); ok {
		defaultFace = multi.FaceForRune(0)
	}
	for _, glyph := range glyphs {
		owner := glyph.Face
		if owner == nil {
			owner = defaultFace
		}
		if owner == nil || owner.Source() == nil {
			return GlyphMaskBatch{}, fmt.Errorf("glyph mask shaped: fallback face has no FontSource")
		}
	}
	return e.layoutMultiFaceShapedGlyphs(face, glyphs, x, y, color, matrix, deviceScale, isCJK, aliased), nil
}

// layoutMultiFaceText keeps fallback glyphs on the GPU by rasterizing each
// source-font run into the same atlas. The resulting quads are appended in
// source order, so one queued GlyphMaskBatch preserves batching and advances.
// e.mu must be held by the caller.
func (e *GlyphMaskEngine) layoutMultiFaceText(
	runs []text.FontRun,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	aliased bool,
) GlyphMaskBatch {
	if len(runs) == 0 {
		return GlyphMaskBatch{}
	}

	var result GlyphMaskBatch
	for _, run := range runs {
		if run.Face == nil {
			continue
		}
		var shaped []text.ShapedGlyph
		for glyph := range run.Face.Glyphs(run.Text) {
			shaped = append(shaped, text.ShapedGlyph{
				Face:  run.Face,
				GID:   glyph.GID,
				X:     run.Offset + glyph.X,
				Y:     glyph.Y,
				IsCJK: text.IsCJKRune(glyph.Rune),
			})
		}
		batch := e.layoutShapedGlyphsForFace(run.Face, shaped, x, y, color, matrix, deviceScale, run.IsCJK, aliased)
		appendGlyphMaskRun(&result, &batch)
	}
	return result
}

// layoutMultiFaceShapedGlyphs dispatches source-aware shaped glyphs in
// contiguous face groups. Glyphs without an embedded Face retain the legacy
// contract and use the first fallback face.
// e.mu must be held by the caller.
func (e *GlyphMaskEngine) layoutMultiFaceShapedGlyphs(
	face text.Face,
	glyphs []text.ShapedGlyph,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
	aliased bool,
) GlyphMaskBatch {
	if face == nil || len(glyphs) == 0 {
		return GlyphMaskBatch{}
	}
	var defaultFace text.Face
	if multi, ok := face.(*text.MultiFace); ok {
		defaultFace = multi.FaceForRune(0)
	}
	var result GlyphMaskBatch
	start := 0
	for start < len(glyphs) {
		owner := glyphs[start].Face
		groupSourceAware := owner != nil
		if owner == nil {
			owner = defaultFace
		}
		end := start + 1
		groupIsCJK := glyphs[start].IsCJK
		for end < len(glyphs) {
			next := glyphs[end].Face
			if next == nil {
				next = defaultFace
			}
			if next != owner || glyphs[end].IsCJK != groupIsCJK {
				break
			}
			end++
		}
		group := make([]text.ShapedGlyph, end-start)
		copy(group, glyphs[start:end])
		for i := range group {
			if group[i].Face == nil {
				group[i].Face = owner
			}
		}
		// Keep the explicit caller hint only for legacy glyphs that predate the
		// per-glyph IsCJK bit. Source-aware Shape results carry the exact script
		// class and must not let an adjacent Latin glyph force full hinting on a
		// CJK glyph (or vice versa).
		groupCJK := groupIsCJK
		if !groupSourceAware {
			groupCJK = isCJK
		}
		batch := e.layoutShapedGlyphsForFace(owner, group, x, y, color, matrix, deviceScale, groupCJK, aliased)
		appendGlyphMaskRun(&result, &batch)
		start = end
	}
	return result
}

// appendGlyphMaskRun appends src onto dst in paint order. A run that starts
// on a different atlas page records a page change at the join. src's own
// page changes are shifted by the quad offset.
func appendGlyphMaskRun(dst, src *GlyphMaskBatch) {
	if len(src.Quads) == 0 {
		return
	}
	if len(dst.Quads) == 0 {
		*dst = *src
		return
	}
	base := len(dst.Quads)
	if src.AtlasPageIndex != glyphMaskRunPage(dst) {
		dst.pageChanges = append(dst.pageChanges, glyphPageChange{base, src.AtlasPageIndex})
	}
	for i := range src.pageChanges {
		change := src.pageChanges[i]
		change.quadIndex += base
		dst.pageChanges = append(dst.pageChanges, change)
	}
	dst.Quads = append(dst.Quads, src.Quads...)
	dst.IsLCD = dst.IsLCD || src.IsLCD
}

// glyphMaskRunPage is the atlas page of the last quad in b.
func glyphMaskRunPage(b *GlyphMaskBatch) int {
	if n := len(b.pageChanges); n > 0 {
		return b.pageChanges[n-1].page
	}
	return b.AtlasPageIndex
}

// layoutShapedGlyphsForFace is the single-source implementation shared by
// fallback text and source-aware shaped runs. e.mu must be held by the caller.
func (e *GlyphMaskEngine) layoutShapedGlyphsForFace(
	face text.Face,
	glyphs []text.ShapedGlyph,
	x, y float64,
	color gg.RGBA,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
	aliased bool,
) GlyphMaskBatch {
	if face == nil || len(glyphs) == 0 {
		return GlyphMaskBatch{}
	}
	fontSize := face.Size() * deviceScale
	if fontSize <= 0 {
		fontSize = face.Size()
	}
	fontSource := face.Source()
	if fontSource == nil {
		return GlyphMaskBatch{}
	}
	fontID := computeGlyphMaskFontID(fontSource)
	hinting := selectGlyphMaskHinting(fontSize, matrix, isCJK, deviceScale)
	useLCD := !aliased && e.lcdLayout != text.LCDLayoutNone && selectGlyphMaskLCD(fontSize, matrix)
	premul := color.Premultiply()
	batchColor := [4]float32{float32(premul.R), float32(premul.G), float32(premul.B), float32(premul.A)}
	lcdLayout := e.lcdLayout
	lcdFilter := e.lcdFilter
	if aliased {
		lcdLayout = text.LCDLayoutNone
		lcdFilter = text.LCDFilter{}
	}
	return e.layoutGlyphs(glyphs, x, y, fontSize, fontID, fontSource.Parsed(), hinting, useLCD, lcdLayout, face.Variations(), &lcdFilter, batchColor, matrix, deviceScale, isCJK, aliased)
}

// snapXGrid precomputes the integer device-space X position for each glyph by
// accumulating ROUNDED advances. Rounding each glyph's absolute position
// independently would make adjacent advances jitter by ±1px and open visible
// gaps inside words ("anyway" -> "an yway"); rounding the advance makes every
// like-advance the same integer, so spacing is uniform while stems stay
// pixel-aligned and crisp. This is the standard hinted-text layout
// (FreeType/GDI integer advances).
func snapXGrid(glyphs []text.ShapedGlyph, x, deviceScale float64) []float64 {
	out := make([]float64, len(glyphs))
	pen := math.Round((x + glyphs[0].X) * deviceScale)
	for i := range glyphs {
		out[i] = pen
		if i+1 < len(glyphs) {
			pen += math.Round((glyphs[i+1].X - glyphs[i].X) * deviceScale)
		}
	}
	return out
}

// glyphPlacement computes the device-space position (returned in user space as
// absX/absY) and sub-pixel fraction for one glyph, applying hinting
// pixel-snapping. Y is snapped for any hinting (baseline / horizontal stems
// grid-fit to the pixel grid). X is snapped to the precomputed rounded-advance
// grid (snappedDevX) when snapX is set, so vertical stems stay crisp while
// spacing remains even. The fraction MUST be measured in device space: the mask
// is rasterized at device size and the quad is scaled by deviceScale at flush.
func glyphPlacement(absX, absY, deviceScale float64, hinting text.Hinting, snappedDevX float64, snapX bool) (px, py, fracX, fracY float64) {
	devX := absX * deviceScale
	devY := absY * deviceScale
	fracX = devX - math.Floor(devX)
	fracY = devY - math.Floor(devY)
	if hinting != text.HintingNone {
		fracY = 0
		absY = math.Round(devY) / deviceScale
	}
	if snapX {
		fracX = 0
		absX = snappedDevX / deviceScale
	}
	return absX, absY, fracX, fracY
}

// layoutGlyphs is the common implementation for LayoutText, LayoutTextAliased,
// LayoutShapedGlyphs, and LayoutShapedGlyphsAliased. Must be called with e.mu held.
//
// When aliased is true, glyphs are rasterized with binary coverage (0/255 only)
// using RasterizeAliased instead of RasterizeHinted, and the cache key has the
// GlyphMaskFlagAliased flag set to prevent mixing AA and aliased masks.
func (e *GlyphMaskEngine) layoutGlyphs(
	glyphs []text.ShapedGlyph,
	x, y float64,
	fontSize float64,
	fontID uint64,
	parsed text.ParsedFont,
	hinting text.Hinting,
	useLCD bool,
	lcdLayout text.LCDLayout,
	variations []text.FontVariation,
	lcdFilter *text.LCDFilter,
	batchColor [4]float32,
	matrix gg.Matrix,
	deviceScale float64,
	isCJK bool,
	aliased bool,
) GlyphMaskBatch {
	var quads []GlyphMaskQuad
	var batchIsLCD bool
	var firstPage, currentPage int
	var pageChanges []glyphPageChange

	// ADR-054: compute variation hash for cache key differentiation.
	varHash := text.VariationHash(variations)

	// Full hinting grid-fits stems to the integer pixel grid, so fully hinted
	// glyphs must be placed at integer device pixels (snapXGrid). LCD keeps
	// sub-pixel X (it selects the R/G/B phase), so it is excluded.
	snapX := hinting == text.HintingFull && !useLCD
	var snappedDevX []float64
	if snapX && len(glyphs) > 0 {
		snappedDevX = snapXGrid(glyphs, x, deviceScale)
	}

	for i := range glyphs {
		glyph := glyphs[i]
		// Compute the device-space placement and sub-pixel fraction for this
		// glyph, applying hinting pixel-snapping (see glyphPlacement). snapped
		// is only consulted when snapX is set.
		var snapped float64
		if snapX {
			snapped = snappedDevX[i]
		}
		absX, absY, fracX, fracY := glyphPlacement(x+glyph.X, y+glyph.Y, deviceScale, hinting, snapped, snapX)

		// Size bucket quantization (Skia pattern): under atlas pressure,
		// rasterize at a coarse bucket size and scale quads to actual size.
		// ADR-027: CJK glyphs always rasterize at exact size — bucket scaling
		// is visible on dense CJK strokes. Skia never buckets DirectMask glyphs.
		rasterSize := fontSize
		bucketScale := 1.0
		var key text.GlyphMaskKey
		if e.atlas.UnderPressure() && !isCJK {
			key = text.MakeGlyphMaskKeyBucketed(fontID, glyph.GID, fontSize, fracX, fracY)
			rasterSize = float64(key.SizeQ4) / 16.0
			if rasterSize > 0 {
				bucketScale = fontSize / rasterSize
			}
		} else {
			key = text.MakeGlyphMaskKey(fontID, glyph.GID, fontSize, fracX, fracY)
		}

		// Set aliased flag in cache key so aliased and AA masks are stored separately.
		if aliased {
			key.Flags = text.GlyphMaskFlagAliased
		}
		// ADR-054: include variation hash in cache key.
		key.VariationHash = varHash

		region, rErr := e.rasterizeGlyph(key, parsed, glyph.GID, rasterSize, fracX, fracY, hinting, useLCD, aliased, *lcdFilter, lcdLayout, variations)
		if rErr != nil {
			slogger().Warn("glyph mask rasterize failed", "gid", glyph.GID, "err", rErr)
			continue
		}

		// Empty glyph (e.g., space) — no quad needed.
		if region.Width <= 0 || region.Height <= 0 {
			continue
		}

		// Position the quad in user space using glyph bearings.
		// BearingX: offset from glyph origin to left edge of mask.
		// BearingY: offset from baseline to top edge of mask (positive = above).
		//
		// The mask was rasterized at deviceScale * rasterSize. We convert
		// mask pixel coordinates to user space by dividing by deviceScale,
		// then scale by bucketScale to match the actual display size.
		// In normal mode bucketScale=1.0 (no-op). In bucketed mode
		// bucketScale = actualSize/bucketSize (Skia strikeToSourceScale).
		scale := bucketScale / deviceScale

		// For LCD glyphs, the atlas region.Width is 3x the logical pixel width.
		// The screen quad width must use the logical width (region.Width / 3).
		regionLogicalW := region.Width
		if region.IsLCD {
			regionLogicalW = region.Width / 3
		}

		qx0 := float32(absX + float64(region.BearingX)*scale)
		qy0 := float32(absY - float64(region.BearingY)*scale) // flip Y: bearing is up, screen is down
		qx1 := qx0 + float32(float64(regionLogicalW)*scale)
		qy1 := qy0 + float32(float64(region.Height)*scale)

		if region.IsLCD {
			batchIsLCD = true
		}

		if len(quads) == 0 {
			firstPage = region.AtlasIndex
		} else if currentPage != region.AtlasIndex {
			pageChanges = append(pageChanges, glyphPageChange{len(quads), region.AtlasIndex})
		}
		currentPage = region.AtlasIndex

		quads = append(quads, GlyphMaskQuad{
			X0: qx0, Y0: qy0,
			X1: qx1, Y1: qy1,
			U0: region.U0, V0: region.V0,
			U1: region.U1, V1: region.V1,
		})
	}

	if len(quads) == 0 {
		return GlyphMaskBatch{}
	}

	// Store device-space CTM only — ortho projection is deferred to flush time
	// when the actual render target dimensions are known (ADR-025, Skia sk_RTAdjust pattern).
	// This enables correct rendering to offscreen textures of any size.

	// Atlas dimensions for the LCD shader's texel stepping.
	atlasConfig := e.atlas.Config()
	atlasSize := float32(atlasConfig.Size)

	return GlyphMaskBatch{
		Quads:          quads,
		Transform:      matrix,
		Color:          batchColor,
		IsLCD:          batchIsLCD,
		AtlasWidth:     atlasSize,
		AtlasHeight:    atlasSize,
		AtlasPageIndex: firstPage,
		pageChanges:    pageChanges,
	}
}

// rasterizeGlyph dispatches glyph rasterization to the appropriate method
// based on rendering mode (LCD, aliased, or standard AA). Must be called
// with e.mu held.
func (e *GlyphMaskEngine) rasterizeGlyph(
	key text.GlyphMaskKey,
	parsed text.ParsedFont,
	gid text.GlyphID,
	size float64,
	fracX, fracY float64,
	hinting text.Hinting,
	useLCD, aliased bool,
	lcdFilter text.LCDFilter,
	lcdLayout text.LCDLayout,
	variations []text.FontVariation,
) (text.GlyphMaskRegion, error) {
	switch {
	case useLCD:
		return e.rasterizeLCDGlyph(key, parsed, gid, size, fracX, fracY, hinting, lcdFilter, lcdLayout)
	case aliased:
		return e.atlas.GetOrRasterize(key, func() ([]byte, int, int, float32, float32, error) {
			result, err := e.rasterizer.RasterizeAliasedVar(parsed, gid, size, fracX, fracY, hinting, variations)
			if err != nil {
				return nil, 0, 0, 0, 0, err
			}
			if result == nil {
				return nil, 0, 0, 0, 0, nil // empty glyph (space)
			}
			return result.Mask, result.Width, result.Height, result.BearingX, result.BearingY, nil
		})
	default:
		return e.atlas.GetOrRasterize(key, func() ([]byte, int, int, float32, float32, error) {
			result, err := e.rasterizer.RasterizeHintedVar(parsed, gid, size, fracX, fracY, hinting, variations)
			if err != nil {
				return nil, 0, 0, 0, 0, err
			}
			if result == nil {
				return nil, 0, 0, 0, 0, nil // empty glyph (space)
			}
			return result.Mask, result.Width, result.Height, result.BearingX, result.BearingY, nil
		})
	}
}

// SyncAtlasTextures uploads dirty atlas pages to the GPU as R8 textures.
// Must be called before rendering any glyph mask batches. Creates new
// textures on first use and re-uploads data when pages are modified.
func (e *GlyphMaskEngine) SyncAtlasTextures(device *wgpu.Device, queue *wgpu.Queue) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	dirtyPages := e.atlas.DirtyPages()
	if len(dirtyPages) == 0 {
		return nil
	}

	for _, idx := range dirtyPages {
		r8Data, pageSize, _ := e.atlas.PageR8Data(idx)
		if r8Data == nil || pageSize == 0 {
			continue
		}

		// Ensure texture/view slices are large enough.
		for len(e.pageTextures) <= idx {
			e.pageTextures = append(e.pageTextures, nil)
			e.pageViews = append(e.pageViews, nil)
		}

		size := uint32(pageSize) //nolint:gosec // atlas size always fits uint32

		// Create texture on first use.
		if e.pageTextures[idx] == nil {
			tex, err := device.CreateTexture(&wgpu.TextureDescriptor{
				Label:         fmt.Sprintf("glyph_mask_atlas_%d", idx),
				Size:          wgpu.Extent3D{Width: size, Height: size, DepthOrArrayLayers: 1},
				MipLevelCount: 1,
				SampleCount:   1,
				Dimension:     gputypes.TextureDimension2D,
				Format:        gputypes.TextureFormatR8Unorm,
				Usage:         gputypes.TextureUsageTextureBinding | gputypes.TextureUsageCopyDst,
			})
			if err != nil {
				return fmt.Errorf("create glyph mask atlas texture %d: %w", idx, err)
			}
			e.pageTextures[idx] = tex

			view, err := device.CreateTextureView(tex, &wgpu.TextureViewDescriptor{
				Label:         fmt.Sprintf("glyph_mask_atlas_%d_view", idx),
				Format:        gputypes.TextureFormatR8Unorm,
				Dimension:     gputypes.TextureViewDimension2D,
				Aspect:        gputypes.TextureAspectAll,
				MipLevelCount: 1,
			})
			if err != nil {
				return fmt.Errorf("create glyph mask atlas view %d: %w", idx, err)
			}
			e.pageViews[idx] = view
		}

		// Upload R8 data. R8 format = 1 byte per pixel, so BytesPerRow = width.
		if err := queue.WriteTexture(
			&wgpu.ImageCopyTexture{
				Texture:  e.pageTextures[idx],
				MipLevel: 0,
			},
			r8Data,
			&wgpu.ImageDataLayout{
				Offset:       0,
				BytesPerRow:  size,
				RowsPerImage: size,
			},
			&wgpu.Extent3D{Width: size, Height: size, DepthOrArrayLayers: 1},
		); err != nil {
			return fmt.Errorf("upload glyph mask atlas %d: %w", idx, err)
		}

		e.atlas.MarkClean(idx)
	}

	return nil
}

// PageTextureView returns the GPU texture view for the given atlas page.
// Returns nil if the page has not been uploaded.
func (e *GlyphMaskEngine) PageTextureView(index int) *wgpu.TextureView {
	e.mu.Lock()
	defer e.mu.Unlock()
	if index < 0 || index >= len(e.pageViews) {
		return nil
	}
	return e.pageViews[index]
}

// Destroy releases all GPU textures held by the engine.
func (e *GlyphMaskEngine) Destroy(device *wgpu.Device) {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, v := range e.pageViews {
		if v != nil {
			v.Release()
		}
	}
	e.pageViews = nil

	for _, t := range e.pageTextures {
		if t != nil {
			t.Release()
		}
	}
	e.pageTextures = nil

	e.atlas.Clear()
}

// Atlas returns the underlying glyph mask atlas (for testing/introspection).
func (e *GlyphMaskEngine) Atlas() *text.GlyphMaskAtlas {
	return e.atlas
}

// rasterizeLCDGlyph rasterizes a glyph with LCD subpixel rendering and stores
// the RGB coverage data in the R8 atlas at 3x width. Returns a cached region
// if already present.
func (e *GlyphMaskEngine) rasterizeLCDGlyph(
	key text.GlyphMaskKey,
	parsed text.ParsedFont,
	gid text.GlyphID,
	fontSize float64,
	fracX, fracY float64,
	hinting text.Hinting,
	filter text.LCDFilter,
	layout text.LCDLayout,
) (text.GlyphMaskRegion, error) {
	// Fast path: check cache.
	if region, ok := e.atlas.Get(key); ok {
		return region, nil
	}

	// Slow path: rasterize with LCD.
	result, err := e.rasterizer.RasterizeLCD(parsed, gid, fontSize, fracX, fracY, hinting, filter, layout)
	if err != nil {
		return text.GlyphMaskRegion{}, fmt.Errorf("lcd glyph rasterize: %w", err)
	}
	if result == nil {
		return text.GlyphMaskRegion{}, nil // empty glyph (space)
	}

	return e.atlas.PutLCD(key, result.Mask, result.Width, result.Height, result.BearingX, result.BearingY)
}

// glyphMaskHintingMaxSize is the maximum font size in device pixels for which
// hinting is auto-enabled. Above this size, outlines are smooth enough that
// grid-fitting provides no visual benefit and can introduce distortion.
const glyphMaskHintingMaxSize = 48.0

// selectGlyphMaskHinting returns the hinting mode for glyph mask rendering.
// Hinting is enabled for small text (≤48px) when the CTM is axis-aligned
// (no rotation or skew), since grid-fitting requires an aligned pixel grid.
//
// CJK text uses reduced hinting (ADR-027): full grid-fitting collapses thin
// CJK strokes. FreeType afcjk module applies Y-direction only; DirectWrite
// uses NATURAL_SYMMETRIC for unhinted CJK fonts; macOS ignores hinting entirely.
func selectGlyphMaskHinting(fontSize float64, matrix gg.Matrix, isCJK bool, deviceScale float64) text.Hinting {
	if matrix.B != 0 || matrix.D != 0 {
		return text.HintingNone
	}

	if fontSize > glyphMaskHintingMaxSize {
		return text.HintingNone
	}

	if isCJK {
		if deviceScale >= 2.0 {
			return text.HintingNone
		}
		return text.HintingVertical
	}

	// Full hinting grid-fits stems for crisp rendering. layoutGlyphs places
	// fully hinted glyphs on integer device pixels using rounded advances, so
	// the grid-fit stems stay pixel-aligned (crisp) while spacing stays even.
	return text.HintingFull
}

// selectGlyphMaskLCD returns true if LCD subpixel rendering should be used
// for the GPU glyph mask pipeline.
//
// LCD subpixel rendering is DISABLED for the GPU pipeline (BUG-TEXT-001,
// ADR-060) because the standard SrcOver blend state cannot perform correct
// per-channel alpha compositing. Per-channel LCD blending requires either
// dual-source blending (not available in WebGPU 1.0) or a two-pass approach.
// Without it, the scalar alpha approximation (max(r,g,b)) produces visible
// color fringing on light backgrounds.
//
// Industry precedent: Vello and Figma never implemented LCD. Chrome deprecated
// LCD text in 2023 (crbug.com/1164275). macOS dropped subpixel AA in Mojave
// (2018). The CPU text path (text.Draw/text.DrawLCD) still handles LCD
// correctly via direct pixel-level per-channel blending.
func selectGlyphMaskLCD(_ float64, _ gg.Matrix) bool {
	// Dev override: force LCD ON for debugging/comparison despite known issues.
	if os.Getenv("GOGPU_TEXT_FORCE_LCD") != "" {
		return true
	}
	// GPU pipeline: always grayscale. LCD requires per-channel blend which
	// standard SrcOver cannot provide. See BUG-TEXT-001 research.
	return false
}

// computeGlyphMaskFontID generates a stable hash identifier for a font source.
// Delegates to text.ComputeFontID — single source of truth for font hashing.
func computeGlyphMaskFontID(source *text.FontSource) uint64 {
	return text.ComputeFontID(source)
}
