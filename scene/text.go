package scene

import (
	"fmt"
	"hash/fnv"
	"sync"
	"unicode/utf8"

	"github.com/gogpu/gg/text"
)

// TextRenderer converts shaped text to scene paths for GPU rendering.
// It supports glyph outlines and handles positioning, transforms, and caching.
//
// TextRenderer is safe for concurrent use.
type TextRenderer struct {
	mu sync.RWMutex

	// extractor extracts glyph outlines from fonts
	extractor *text.OutlineExtractor

	// pathPool reuses Path objects to reduce allocations
	pathPool *PathPool

	// config holds renderer configuration
	config TextRendererConfig

	// cache holds cached glyph outlines (lazy-initialized from global)
	cache *text.GlyphCache
}

// TextRendererConfig holds configuration for TextRenderer.
type TextRendererConfig struct {
	// FlipY inverts the Y-axis for glyph outlines (default: false).
	// Our OutlineExtractor preserves sfnt's Y-down convention
	// (Y=0 at baseline, Y<0 above, Y>0 below), which matches
	// screen coordinates directly. Set to true only if your
	// coordinate system has Y increasing upward.
	FlipY bool

	// SubpixelPositioning enables fractional glyph positioning.
	// When false, glyphs are snapped to integer pixel positions.
	SubpixelPositioning bool

	// HintingEnabled enables font hinting for sharper rendering at small sizes.
	HintingEnabled bool
}

// DefaultTextRendererConfig returns the default configuration.
func DefaultTextRendererConfig() TextRendererConfig {
	return TextRendererConfig{
		FlipY:               false,
		SubpixelPositioning: true,
		HintingEnabled:      false,
	}
}

// NewTextRenderer creates a new text renderer with default configuration.
func NewTextRenderer() *TextRenderer {
	return NewTextRendererWithConfig(DefaultTextRendererConfig())
}

// NewTextRendererWithConfig creates a new text renderer with the given configuration.
func NewTextRendererWithConfig(config TextRendererConfig) *TextRenderer {
	return &TextRenderer{
		extractor: text.NewOutlineExtractor(),
		pathPool:  NewPathPool(),
		config:    config,
	}
}

// Config returns the current configuration.
func (r *TextRenderer) Config() TextRendererConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.config
}

// SetConfig updates the configuration.
func (r *TextRenderer) SetConfig(config TextRendererConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.config = config
}

func (r *TextRenderer) ensureCache() *text.GlyphCache {
	if r.cache == nil {
		r.cache = text.GetGlobalGlyphCache()
	}
	return r.cache
}

func computeSceneTextFontID(source *text.FontSource) uint64 {
	if source == nil {
		return 0
	}
	p := source.Parsed()
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s:%s:%d:%d", source.Name(), p.FullName(), p.NumGlyphs(), p.UnitsPerEm())
	return h.Sum64()
}

func computeSizeKey(size float64) int16 {
	switch {
	case size < 0:
		return 0
	case size > 32767:
		return 32767
	default:
		return int16(size) //nolint:gosec // bounds checked above
	}
}

// RenderedGlyph represents a glyph that has been converted to a path.
type RenderedGlyph struct {
	// Path is the vector path representing the glyph outline.
	// May be nil for non-outline glyphs (bitmap, empty).
	Path *Path

	// Bounds is the bounding box of the rendered glyph.
	Bounds Rect

	// Advance is the distance to the next glyph position.
	Advance float32

	// Position is the glyph position relative to the text origin.
	X, Y float32

	// GID is the glyph ID.
	GID text.GlyphID

	// Type indicates the glyph type.
	Type text.GlyphType

	// Cluster is the source character index.
	Cluster int
}

// RenderGlyph converts a single shaped glyph to a renderable path.
// The path is positioned at the glyph's location and scaled appropriately.
func (r *TextRenderer) RenderGlyph(glyph text.ShapedGlyph, face text.Face) (*RenderedGlyph, error) {
	r.mu.RLock()
	config := r.config
	r.mu.RUnlock()

	// A source-aware shaped glyph owns its local GID. Prefer that owner over
	// the run face so composite runs do not parse a fallback GID through the
	// primary font's cmap/outline tables.
	owner := face
	if glyph.Face != nil {
		owner = glyph.Face
	}
	if owner == nil {
		return nil, &text.FontError{Reason: "face is nil"}
	}

	// Get the font source and size from the owning face.
	source := owner.Source()
	if source == nil {
		return nil, &text.FontError{Reason: "face has no font source"}
	}
	size := owner.Size()
	parsed := source.Parsed()
	if parsed == nil {
		return nil, &text.FontError{Reason: "face has no parsed font"}
	}

	cache := r.ensureCache()
	fontID := computeSceneTextFontID(source)
	sizeKey := computeSizeKey(size)

	// ADR-054: pass variations for variable font gvar deltas.
	variations := owner.Variations()
	varHash := text.VariationHash(variations)

	cacheKey := text.OutlineCacheKey{
		FontID:        fontID,
		GID:           glyph.GID,
		Size:          sizeKey,
		Hinting:       text.HintingNone,
		VariationHash: varHash,
	}
	outline := cache.GetOrCreate(cacheKey, func() *text.GlyphOutline {
		o, err := r.extractor.ExtractOutlineHintedVar(parsed, glyph.GID, size, text.HintingNone, variations)
		if err != nil || o == nil || o.IsEmpty() {
			return nil
		}
		return o
	})

	// Create the rendered glyph
	rendered := &RenderedGlyph{
		Advance: float32(glyph.XAdvance),
		X:       float32(glyph.X),
		Y:       float32(glyph.Y),
		GID:     glyph.GID,
		Type:    text.GlyphTypeOutline,
		Cluster: glyph.Cluster,
	}

	// Handle empty outlines (like space)
	if outline == nil {
		rendered.Path = nil
		rendered.Bounds = EmptyRect()
		return rendered, nil
	}

	// Convert outline to path with positioning
	path := r.outlineToPath(outline, float32(glyph.X), float32(glyph.Y), config)
	rendered.Path = path
	rendered.Bounds = path.Bounds()

	return rendered, nil
}

// RenderGlyphs converts multiple shaped glyphs to renderable paths.
// Returns a slice of rendered glyphs in the same order as input.
func (r *TextRenderer) RenderGlyphs(glyphs []text.ShapedGlyph, face text.Face) ([]*RenderedGlyph, error) {
	if len(glyphs) == 0 {
		return nil, nil
	}
	if face == nil {
		return nil, &text.FontError{Reason: "face is nil"}
	}

	r.mu.RLock()
	config := r.config
	r.mu.RUnlock()

	// Get the font source and size
	source := face.Source()
	if source == nil {
		return r.renderGlyphsWithOwners(glyphs, face)
	}
	parsed := source.Parsed()
	if parsed == nil {
		return nil, &text.FontError{Reason: "face has no parsed font"}
	}
	for i := range glyphs {
		if glyphs[i].Face != nil && glyphs[i].Face != face {
			return r.renderGlyphsWithOwners(glyphs, face)
		}
	}
	size := face.Size()

	cache := r.ensureCache()
	fontID := computeSceneTextFontID(source)
	sizeKey := computeSizeKey(size)

	// ADR-054: pass variations for variable font gvar deltas.
	variations := face.Variations()
	varHash := text.VariationHash(variations)

	// Render all glyphs
	rendered := make([]*RenderedGlyph, len(glyphs))
	for i, glyph := range glyphs {
		rg := &RenderedGlyph{
			Advance: float32(glyph.XAdvance),
			X:       float32(glyph.X),
			Y:       float32(glyph.Y),
			GID:     glyph.GID,
			Type:    text.GlyphTypeOutline,
			Cluster: glyph.Cluster,
		}

		cacheKey := text.OutlineCacheKey{
			FontID:        fontID,
			GID:           glyph.GID,
			Size:          sizeKey,
			Hinting:       text.HintingNone,
			VariationHash: varHash,
		}
		outline := cache.GetOrCreate(cacheKey, func() *text.GlyphOutline {
			o, err := r.extractor.ExtractOutlineHintedVar(parsed, glyph.GID, size, text.HintingNone, variations)
			if err != nil || o == nil || o.IsEmpty() {
				return nil
			}
			return o
		})

		if outline == nil {
			rg.Path = nil
			rg.Bounds = EmptyRect()
			rendered[i] = rg
			continue
		}

		// Convert to path
		path := r.outlineToPath(outline, float32(glyph.X), float32(glyph.Y), config)
		rg.Path = path
		rg.Bounds = path.Bounds()
		rendered[i] = rg
	}

	return rendered, nil
}

// renderGlyphsWithOwners preserves source identity for composite shaped runs.
// RenderGlyph performs the owner/source lookup and keeps output order (with
// nil paths for empty glyphs) while allowing each fallback face to use its own
// outline cache and variation instance.
func (r *TextRenderer) renderGlyphsWithOwners(glyphs []text.ShapedGlyph, face text.Face) ([]*RenderedGlyph, error) {
	rendered := make([]*RenderedGlyph, len(glyphs))
	for i := range glyphs {
		glyph, err := r.RenderGlyph(glyphs[i], face)
		if err != nil {
			return nil, err
		}
		rendered[i] = glyph
	}
	return rendered, nil
}

// RenderRun converts a shaped run to renderable glyphs.
func (r *TextRenderer) RenderRun(run *text.ShapedRun) ([]*RenderedGlyph, error) {
	if run == nil || len(run.Glyphs) == 0 {
		return nil, nil
	}
	return r.RenderGlyphs(run.Glyphs, run.Face)
}

// RenderText shapes and renders text in one operation.
// Uses the global shaper for text shaping.
func (r *TextRenderer) RenderText(str string, face text.Face) ([]*RenderedGlyph, error) {
	if str == "" {
		return nil, nil
	}

	// Shape the text
	shaped := text.Shape(str, face)
	if len(shaped) == 0 {
		return nil, nil
	}

	return r.RenderGlyphs(shaped, face)
}

// outlineToPath converts a text.GlyphOutline to a scene.Path with positioning.
func (r *TextRenderer) outlineToPath(outline *text.GlyphOutline, x, y float32, config TextRendererConfig) *Path {
	if outline == nil || outline.SegmentCount() == 0 {
		return nil
	}

	path := r.pathPool.Get()

	// Y-axis handling: font Y increases upward, screen Y increases downward
	yMul := float32(1.0)
	if config.FlipY {
		yMul = -1.0
	}

	segments := outline.Segments
	for i, seg := range segments {
		switch seg.Op {
		case text.OutlineOpMoveTo:
			// Skip degenerate contours: MoveTo followed by another MoveTo
			// or at end of segments produces a dot artifact.
			if i+1 < len(segments) && segments[i+1].Op == text.OutlineOpMoveTo {
				continue
			}
			if i+1 >= len(segments) {
				continue
			}
			px := x + seg.Points[0].X
			py := y + seg.Points[0].Y*yMul
			path.MoveTo(px, py)

		case text.OutlineOpLineTo:
			px := x + seg.Points[0].X
			py := y + seg.Points[0].Y*yMul
			path.LineTo(px, py)

		case text.OutlineOpQuadTo:
			cx := x + seg.Points[0].X
			cy := y + seg.Points[0].Y*yMul
			px := x + seg.Points[1].X
			py := y + seg.Points[1].Y*yMul
			path.QuadTo(cx, cy, px, py)

		case text.OutlineOpCubicTo:
			c1x := x + seg.Points[0].X
			c1y := y + seg.Points[0].Y*yMul
			c2x := x + seg.Points[1].X
			c2y := y + seg.Points[1].Y*yMul
			px := x + seg.Points[2].X
			py := y + seg.Points[2].Y*yMul
			path.CubicTo(c1x, c1y, c2x, c2y, px, py)
		}
	}

	return path
}

// ToCompositePath combines multiple rendered glyphs into a single path.
// This is useful for text that will be rendered as a single unit.
func (r *TextRenderer) ToCompositePath(glyphs []*RenderedGlyph) *Path {
	if len(glyphs) == 0 {
		return nil
	}

	composite := NewPath()
	for _, rg := range glyphs {
		if rg.Path != nil && !rg.Path.IsEmpty() {
			appendPath(composite, rg.Path)
		}
	}

	return composite
}

// appendPath appends one path to another.
func appendPath(dst, src *Path) {
	if src == nil || src.IsEmpty() {
		return
	}

	srcVerbs := src.Verbs()
	srcPoints := src.Points()
	pointIdx := 0

	for _, verb := range srcVerbs {
		switch verb {
		case MoveTo:
			dst.MoveTo(srcPoints[pointIdx], srcPoints[pointIdx+1])
			pointIdx += 2
		case LineTo:
			dst.LineTo(srcPoints[pointIdx], srcPoints[pointIdx+1])
			pointIdx += 2
		case QuadTo:
			dst.QuadTo(srcPoints[pointIdx], srcPoints[pointIdx+1],
				srcPoints[pointIdx+2], srcPoints[pointIdx+3])
			pointIdx += 4
		case CubicTo:
			dst.CubicTo(srcPoints[pointIdx], srcPoints[pointIdx+1],
				srcPoints[pointIdx+2], srcPoints[pointIdx+3],
				srcPoints[pointIdx+4], srcPoints[pointIdx+5])
			pointIdx += 6
		case Close:
			dst.Close()
		}
	}
}

// TextBounds computes the bounding box for rendered text.
func TextBounds(glyphs []*RenderedGlyph) Rect {
	if len(glyphs) == 0 {
		return EmptyRect()
	}

	bounds := EmptyRect()
	for _, rg := range glyphs {
		if rg.Path != nil {
			bounds = bounds.Union(rg.Bounds)
		}
	}

	return bounds
}

// TextAdvance returns the total advance width of rendered glyphs.
func TextAdvance(glyphs []*RenderedGlyph) float32 {
	if len(glyphs) == 0 {
		return 0
	}

	// The advance is the position of the last glyph plus its advance
	last := glyphs[len(glyphs)-1]
	return last.X + last.Advance
}

// TextRendererPool manages a pool of TextRenderers for concurrent use.
type TextRendererPool struct {
	pool sync.Pool
}

// NewTextRendererPool creates a new pool of text renderers.
func NewTextRendererPool() *TextRendererPool {
	return &TextRendererPool{
		pool: sync.Pool{
			New: func() any {
				return NewTextRenderer()
			},
		},
	}
}

// Get retrieves a renderer from the pool.
func (p *TextRendererPool) Get() *TextRenderer {
	return p.pool.Get().(*TextRenderer)
}

// Put returns a renderer to the pool.
func (p *TextRendererPool) Put(r *TextRenderer) {
	if r != nil {
		p.pool.Put(r)
	}
}

// DrawText shapes text and records it as a TagText glyph run in the scene.
// Shaping (HarfBuzz) is performed once at recording time. Resolution to pixels
// (atlas, outline, text op) is deferred to render/playback time via the renderer's
// text resolution capability. See ADR-022.
//
// Breaking change from v0.45: previously converted glyphs to vector paths
// (one Fill per glyph, no hinting). Now stores compact glyph references
// that renderers resolve at playback time with full hinting and atlas batching.
func (s *Scene) DrawText(str string, face text.Face, x, y float32, brush Brush) error {
	if str == "" {
		return nil
	}
	if face == nil {
		return &text.FontError{Reason: "face is nil"}
	}

	shaped := text.Shape(str, face)
	if len(shaped) == 0 {
		return nil
	}

	return s.encodeTextRun(str, shaped, face, x, y, brush)
}

// DrawGlyphs draws pre-shaped glyphs to the scene as a TagText glyph run.
// Like DrawText but skips shaping — use when glyphs are already shaped.
// The original text string is required for GPU renderer's DrawString path.
func (s *Scene) DrawGlyphs(str string, glyphs []text.ShapedGlyph, face text.Face, x, y float32, brush Brush) error {
	if len(glyphs) == 0 {
		return nil
	}
	if face == nil {
		return &text.FontError{Reason: "face is nil"}
	}

	return s.encodeTextRun(str, glyphs, face, x, y, brush)
}

// encodeTextRun encodes pre-shaped glyphs as a TagText command.
func (s *Scene) encodeTextRun(str string, glyphs []text.ShapedGlyph, face text.Face, x, y float32, brush Brush) error {
	source := face.Source()
	if source == nil {
		return &text.FontError{Reason: "face has no font source"}
	}
	// TagText stores TextLen and GlyphCount as uint16: reject oversized input
	// before registering anything or encoding a truncated count.
	if len(str) > 65535 {
		return &text.FontError{Reason: "text string exceeds 65535 bytes (TagText TextLen is uint16)"}
	}
	if len(glyphs) > 65535 {
		return &text.FontError{Reason: "glyph count exceeds 65535 (TagText GlyphCount is uint16)"}
	}

	fontID := s.RegisterFont(source)
	enc := s.currentEncoding()

	// Encode transform if not identity.
	combinedTransform := s.currentTransform
	if !combinedTransform.IsIdentity() {
		enc.EncodeTransform(combinedTransform)
	}

	// Register brush.
	brushIdx := len(enc.brushes)
	enc.brushes = append(enc.brushes, brush)

	// Build glyph entries.
	entries := make([]GlyphEntry, len(glyphs))
	for i, g := range glyphs {
		entries[i] = GlyphEntry{
			GlyphID: g.GID,
			X:       float32(g.X),
			Y:       float32(g.Y),
		}
	}

	// Detect CJK from first rune (ADR-027).
	flags := TextFlagHinting
	if r, _ := utf8.DecodeRuneInString(str); r != utf8.RuneError && text.IsCJKRune(r) {
		flags |= TextFlagCJK
	}

	//nolint:gosec // G115: len(glyphs) and len(str) are checked against 65535 at the top of encodeTextRun
	run := GlyphRunData{
		FontSourceID: fontID,
		FontSize:     float32(face.Size()),
		GlyphCount:   uint16(len(glyphs)),
		Flags:        flags,
		OriginX:      x,
		OriginY:      y,
		BrushIndex:   uint32(brushIdx),
		TextLen:      uint16(len(str)),
	}

	enc.EncodeText(run, entries, str)

	s.version++
	return nil
}

// TextShape represents a shaped text string as a scene Shape.
// This allows text to be used with fill/stroke operations.
type TextShape struct {
	path *Path
}

// NewTextShape creates a TextShape from text.
// The text is shaped and converted to a path at the specified position.
func NewTextShape(str string, face text.Face, x, y float32) (*TextShape, error) {
	if str == "" {
		return &TextShape{path: NewPath()}, nil
	}

	renderer := NewTextRenderer()
	rendered, err := renderer.RenderText(str, face)
	if err != nil {
		return nil, err
	}

	// Combine all glyph paths with offset
	composite := NewPath()
	for _, rg := range rendered {
		if rg.Path != nil && !rg.Path.IsEmpty() {
			// Transform path to final position
			transformed := rg.Path.Transform(TranslateAffine(x, y))
			appendPath(composite, transformed)
		}
	}

	return &TextShape{path: composite}, nil
}

// ToPath returns the path representation of the text.
func (ts *TextShape) ToPath() *Path {
	return ts.path
}

// Bounds returns the bounding rectangle of the text.
func (ts *TextShape) Bounds() Rect {
	if ts.path == nil {
		return EmptyRect()
	}
	return ts.path.Bounds()
}
