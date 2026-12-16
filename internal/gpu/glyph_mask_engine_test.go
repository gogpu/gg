//go:build !nogpu

package gpu

import (
	"testing"

	"golang.org/x/image/font/gofont/goregular"

	"github.com/gogpu/gg"
	"github.com/gogpu/gg/text"
)

func TestGlyphMaskEngineLayoutShapedGlyphsAliasedUsesBinaryCoverage(t *testing.T) {
	source, err := text.NewFontSource(goregular.TTF)
	if err != nil {
		t.Fatalf("NewFontSource: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })
	face := source.Face(24)
	var glyphs []text.ShapedGlyph
	for glyph := range face.Glyphs("O") {
		glyphs = append(glyphs, text.ShapedGlyph{GID: glyph.GID, X: glyph.X, Y: glyph.Y})
	}

	engine := NewGlyphMaskEngine()
	engine.SetLCDLayout(text.LCDLayoutRGB)
	batch, err := engine.LayoutShapedGlyphsAliased(
		face, glyphs, 0, 30, gg.RGBA{A: 1}, gg.Identity(), 1, false,
	)
	if err != nil {
		t.Fatalf("LayoutShapedGlyphsAliased: %v", err)
	}
	if len(batch.Quads) == 0 {
		t.Fatal("LayoutShapedGlyphsAliased produced no quads")
	}
	if batch.IsLCD {
		t.Error("aliased shaped glyphs used LCD coverage")
	}

	atlas, _, _ := engine.Atlas().PageR8Data(0)
	hasInk := false
	for _, alpha := range atlas {
		if alpha != 0 && alpha != 255 {
			t.Fatalf("aliased shaped atlas contains intermediate alpha %d", alpha)
		}
		if alpha == 255 {
			hasInk = true
		}
	}
	if !hasInk {
		t.Fatal("aliased shaped atlas contains no glyph pixels")
	}
}

func TestAppendGlyphMaskRunIgnoresEmpty(t *testing.T) {
	dst := GlyphMaskBatch{Quads: []GlyphMaskQuad{{}}, AtlasPageIndex: 2}
	appendGlyphMaskRun(&dst, &GlyphMaskBatch{})
	if len(dst.Quads) != 1 || dst.AtlasPageIndex != 2 {
		t.Fatalf("empty run changed dst: %+v", dst)
	}
}

func TestAppendGlyphMaskRunOffsetsPageChanges(t *testing.T) {
	dst := GlyphMaskBatch{
		Quads:          []GlyphMaskQuad{{}, {}},
		AtlasPageIndex: 0,
		pageChanges:    []glyphPageChange{{quadIndex: 1, page: 1}},
	}
	// Continues on page 1, then switches to page 2 at its second quad.
	src := GlyphMaskBatch{
		Quads:          []GlyphMaskQuad{{}, {}},
		AtlasPageIndex: 1,
		pageChanges:    []glyphPageChange{{quadIndex: 1, page: 2}},
	}
	appendGlyphMaskRun(&dst, &src)
	want := []glyphPageChange{
		{quadIndex: 1, page: 1},
		{quadIndex: 3, page: 2},
	}
	if len(dst.Quads) != 4 {
		t.Fatalf("quads = %d, want 4", len(dst.Quads))
	}
	if len(dst.pageChanges) != len(want) {
		t.Fatalf("pageChanges = %+v, want %+v", dst.pageChanges, want)
	}
	for i := range want {
		if dst.pageChanges[i] != want[i] {
			t.Fatalf("pageChanges = %+v, want %+v", dst.pageChanges, want)
		}
	}
	if dst.AtlasPageIndex != 0 {
		t.Fatalf("AtlasPageIndex = %d, want 0", dst.AtlasPageIndex)
	}
}

func TestLayoutGlyphsRecordsPageChangeInsideTheRun(t *testing.T) {
	source, err := text.NewFontSource(goregular.TTF)
	if err != nil {
		t.Fatalf("NewFontSource: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })

	engine := NewGlyphMaskEngine()
	atlas, err := text.NewGlyphMaskAtlas(text.GlyphMaskAtlasConfig{
		Size: 64, Padding: 1, MaxAtlases: 4, MaxEntries: 32,
	})
	if err != nil {
		t.Fatalf("NewGlyphMaskAtlas: %v", err)
	}
	engine.atlas = atlas

	const size = 56.0
	batch, err := engine.LayoutText(source.Face(size), "AB", 0, size, gg.RGBA{A: 1}, gg.Identity(), 1)
	if err != nil {
		t.Fatalf("LayoutText: %v", err)
	}
	if len(batch.Quads) != 2 || batch.AtlasPageIndex != 0 || len(batch.pageChanges) != 1 || batch.pageChanges[0] != (glyphPageChange{quadIndex: 1, page: 1}) {
		t.Fatalf("quads %d page %d changes %+v", len(batch.Quads), batch.AtlasPageIndex, batch.pageChanges)
	}
}

func TestMultiFaceLayoutRecordsAtlasPageSpan(t *testing.T) {
	source, err := text.NewFontSource(goregular.TTF)
	if err != nil {
		t.Fatalf("NewFontSource: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })

	// A and B are different source faces, so layout merges two glyph runs.
	// A 64px page holds one of these masks and sends the next to page 1.
	const size = 56.0
	faceA := text.NewFilteredFace(source.Face(size), text.UnicodeRange{Start: 'A', End: 'A'})
	faceB := text.NewFilteredFace(source.Face(size), text.UnicodeRange{Start: 'B', End: 'B'})
	multi, err := text.NewMultiFace(faceA, faceB)
	if err != nil {
		t.Fatalf("NewMultiFace: %v", err)
	}

	layout := func(t *testing.T, shaped bool) GlyphMaskBatch {
		t.Helper()
		engine := NewGlyphMaskEngine()
		atlas, err := text.NewGlyphMaskAtlas(text.GlyphMaskAtlasConfig{
			Size:       64,
			Padding:    1,
			MaxAtlases: 4,
			MaxEntries: 32,
		})
		if err != nil {
			t.Fatalf("NewGlyphMaskAtlas: %v", err)
		}
		engine.atlas = atlas

		color := gg.RGBA{A: 1}
		if !shaped {
			batch, err := engine.LayoutText(multi, "AB", 0, size, color, gg.Identity(), 1)
			if err != nil {
				t.Fatalf("LayoutText: %v", err)
			}
			return batch
		}
		glyphs := text.Shape("AB", multi)
		batch, err := engine.LayoutShapedGlyphs(multi, glyphs, 0, size, color, gg.Identity(), 1, false)
		if err != nil {
			t.Fatalf("LayoutShapedGlyphs: %v", err)
		}
		return batch
	}

	want := []glyphPageChange{{quadIndex: 1, page: 1}}
	for _, shaped := range []bool{false, true} {
		name := "text"
		if shaped {
			name = "shaped"
		}
		t.Run(name, func(t *testing.T) {
			batch := layout(t, shaped)
			if len(batch.Quads) != 2 {
				t.Fatalf("quads = %d, want 2 (page %d, changes %v)", len(batch.Quads), batch.AtlasPageIndex, batch.pageChanges)
			}
			if batch.AtlasPageIndex != 0 {
				t.Fatalf("AtlasPageIndex = %d, want 0", batch.AtlasPageIndex)
			}
			if len(batch.pageChanges) != 1 || batch.pageChanges[0] != want[0] {
				t.Fatalf("pageChanges = %+v, want %+v", batch.pageChanges, want)
			}
		})
	}
}

func TestGlyphMaskEngineMultiFaceStaysOnGPUAndPreservesShapedRuns(t *testing.T) {
	source, err := text.NewFontSource(goregular.TTF)
	if err != nil {
		t.Fatalf("NewFontSource: %v", err)
	}
	t.Cleanup(func() { _ = source.Close() })
	latin := text.NewFilteredFace(source.Face(20), text.RangeBasicLatin)
	cyrillic := text.NewFilteredFace(source.Face(20), text.RangeCyrillic)
	face, err := text.NewMultiFace(latin, cyrillic)
	if err != nil {
		t.Fatalf("NewMultiFace: %v", err)
	}

	engine := NewGlyphMaskEngine()
	batch, err := engine.LayoutText(face, "AБ", 0, 24, gg.RGBA{A: 1}, gg.Identity(), 1)
	if err != nil {
		t.Fatalf("LayoutText(MultiFace): %v", err)
	}
	if len(batch.Quads) < 2 {
		t.Fatalf("LayoutText(MultiFace) emitted %d quads, want at least 2", len(batch.Quads))
	}

	shaped := text.Shape("AБ", face)
	if len(shaped) < 2 || shaped[0].Face != latin || shaped[1].Face != cyrillic {
		t.Fatalf("Shape did not retain source faces: %#v", shaped)
	}
	shapedBatch, err := engine.LayoutShapedGlyphs(face, shaped, 0, 24, gg.RGBA{A: 1}, gg.Identity(), 1, false)
	if err != nil {
		t.Fatalf("LayoutShapedGlyphs(MultiFace): %v", err)
	}
	if len(shapedBatch.Quads) < 2 {
		t.Fatalf("LayoutShapedGlyphs(MultiFace) emitted %d quads, want at least 2", len(shapedBatch.Quads))
	}

	filtered := text.NewFilteredFace(face, text.RangeBasicLatin)
	filteredBatch, err := engine.LayoutText(filtered, "AБ", 0, 24, gg.RGBA{A: 1}, gg.Identity(), 1)
	if err != nil {
		t.Fatalf("LayoutText(FilteredFace(MultiFace)): %v", err)
	}
	if len(filteredBatch.Quads) == 0 {
		t.Fatal("LayoutText(FilteredFace(MultiFace)) dropped the allowed fallback run")
	}
	filteredGlyphs := text.Shape("AБ", filtered)
	filteredShaped, err := engine.LayoutShapedGlyphs(filtered, filteredGlyphs, 0, 24, gg.RGBA{A: 1}, gg.Identity(), 1, false)
	if err != nil {
		t.Fatalf("LayoutShapedGlyphs(FilteredFace(MultiFace)): %v", err)
	}
	if len(filteredShaped.Quads) == 0 {
		t.Fatal("LayoutShapedGlyphs(FilteredFace(MultiFace)) dropped the allowed run")
	}
}

func TestSelectGlyphMaskLCD(t *testing.T) {
	// ADR-060 / BUG-TEXT-001: selectGlyphMaskLCD always returns false for
	// the GPU pipeline because standard SrcOver blend cannot do per-channel
	// alpha compositing. LCD disabled until dual-source blending (FEAT-TEXT-002).
	tests := []struct {
		name     string
		fontSize float64
		matrix   gg.Matrix
		want     bool
	}{
		{
			name:     "small_identity",
			fontSize: 12,
			matrix:   gg.Identity(),
			want:     false,
		},
		{
			name:     "small_translation",
			fontSize: 16,
			matrix:   gg.Matrix{A: 1, B: 0, C: 50, D: 0, E: 1, F: 30},
			want:     false,
		},
		{
			name:     "threshold_48px",
			fontSize: 48,
			matrix:   gg.Identity(),
			want:     false,
		},
		{
			name:     "above_threshold",
			fontSize: 49,
			matrix:   gg.Identity(),
			want:     false,
		},
		{
			name:     "large_72px",
			fontSize: 72,
			matrix:   gg.Identity(),
			want:     false,
		},
		{
			name:     "rotated_small",
			fontSize: 12,
			matrix:   gg.Matrix{A: 0.707, B: -0.707, C: 0, D: 0.707, E: 0.707, F: 0},
			want:     false,
		},
		{
			name:     "skewed",
			fontSize: 14,
			matrix:   gg.Matrix{A: 1, B: 0.3, C: 0, D: 0, E: 1, F: 0},
			want:     false,
		},
		{
			name:     "uniform_scale_small",
			fontSize: 12,
			matrix:   gg.Matrix{A: 2, B: 0, C: 0, D: 0, E: 2, F: 0},
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectGlyphMaskLCD(tt.fontSize, tt.matrix)
			if got != tt.want {
				t.Errorf("selectGlyphMaskLCD(%v, %v) = %v, want %v",
					tt.fontSize, tt.matrix, got, tt.want)
			}
		})
	}
}

func TestGlyphMaskEngine_SetLCDLayout(t *testing.T) {
	engine := NewGlyphMaskEngine()

	// Default should be LCDLayoutNone.
	if engine.LCDLayout() != text.LCDLayoutNone {
		t.Errorf("default LCD layout = %v, want LCDLayoutNone", engine.LCDLayout())
	}

	// Set to RGB.
	engine.SetLCDLayout(text.LCDLayoutRGB)
	if engine.LCDLayout() != text.LCDLayoutRGB {
		t.Errorf("after SetLCDLayout(RGB) = %v, want LCDLayoutRGB", engine.LCDLayout())
	}

	// Set to BGR.
	engine.SetLCDLayout(text.LCDLayoutBGR)
	if engine.LCDLayout() != text.LCDLayoutBGR {
		t.Errorf("after SetLCDLayout(BGR) = %v, want LCDLayoutBGR", engine.LCDLayout())
	}

	// Set back to None.
	engine.SetLCDLayout(text.LCDLayoutNone)
	if engine.LCDLayout() != text.LCDLayoutNone {
		t.Errorf("after SetLCDLayout(None) = %v, want LCDLayoutNone", engine.LCDLayout())
	}
}

func TestGlyphMaskEngine_SetLCDFilter(t *testing.T) {
	engine := NewGlyphMaskEngine()

	key := text.MakeGlyphMaskKey(1, 1, 12, 0, 0)
	if _, err := engine.Atlas().Put(key, []byte{255}, 1, 1, 0, 0); err != nil {
		t.Fatalf("populate atlas: %v", err)
	}

	// Reapplying the same filter preserves compatible cached masks.
	engine.SetLCDFilter(text.DefaultLCDFilter())
	if entries := glyphMaskAtlasEntryCount(engine); entries != 1 {
		t.Fatalf("same filter cleared atlas: entries = %d, want 1", entries)
	}

	// A changed filter invalidates masks that may have used its weights.
	custom := text.LCDFilter{Weights: [5]float32{0.1, 0.2, 0.4, 0.2, 0.1}}
	engine.SetLCDFilter(custom)
	if entries := glyphMaskAtlasEntryCount(engine); entries != 0 {
		t.Fatalf("changed filter retained atlas: entries = %d, want 0", entries)
	}
}

func glyphMaskAtlasEntryCount(engine *GlyphMaskEngine) int {
	hits, misses, entries, pages := engine.Atlas().Stats()
	_ = hits
	_ = misses
	_ = pages
	return entries
}

func TestSelectGlyphMaskHinting(t *testing.T) {
	tests := []struct {
		name        string
		fontSize    float64
		matrix      gg.Matrix
		isCJK       bool
		deviceScale float64
		want        text.Hinting
	}{
		{
			name: "latin_small_identity", fontSize: 12, matrix: gg.Identity(),
			want: text.HintingFull,
		},
		{
			name: "latin_small_translation", fontSize: 16,
			matrix: gg.Matrix{A: 1, B: 0, C: 50, D: 0, E: 1, F: 30},
			want:   text.HintingFull,
		},
		{
			name: "latin_threshold_48px", fontSize: 48, matrix: gg.Identity(),
			want: text.HintingFull,
		},
		{
			name: "latin_above_threshold", fontSize: 49, matrix: gg.Identity(),
			want: text.HintingNone,
		},
		{
			name: "latin_large_72px", fontSize: 72, matrix: gg.Identity(),
			want: text.HintingNone,
		},
		{
			name: "rotated_small", fontSize: 12,
			matrix: gg.Matrix{A: 0.707, B: -0.707, C: 0, D: 0.707, E: 0.707, F: 0},
			want:   text.HintingNone,
		},
		{
			name: "skewed", fontSize: 14,
			matrix: gg.Matrix{A: 1, B: 0.3, C: 0, D: 0, E: 1, F: 0},
			want:   text.HintingNone,
		},
		{
			name: "latin_uniform_scale", fontSize: 12,
			matrix: gg.Matrix{A: 2, B: 0, C: 0, D: 0, E: 2, F: 0},
			want:   text.HintingFull,
		},
		// ADR-027: CJK script-aware hinting
		{
			name: "cjk_small_1x_vertical_only", fontSize: 14, matrix: gg.Identity(),
			isCJK: true, deviceScale: 1.0,
			want: text.HintingVertical,
		},
		{
			name: "cjk_small_2x_none", fontSize: 14, matrix: gg.Identity(),
			isCJK: true, deviceScale: 2.0,
			want: text.HintingNone,
		},
		{
			name: "cjk_large_none", fontSize: 72, matrix: gg.Identity(),
			isCJK: true, deviceScale: 1.0,
			want: text.HintingNone,
		},
		{
			name: "cjk_rotated_none", fontSize: 14,
			matrix: gg.Matrix{A: 0.707, B: -0.707, C: 0, D: 0.707, E: 0.707, F: 0},
			isCJK:  true, deviceScale: 1.0,
			want: text.HintingNone,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := tt.deviceScale
			if ds == 0 {
				ds = 1.0
			}
			got := selectGlyphMaskHinting(tt.fontSize, tt.matrix, tt.isCJK, ds)
			if got != tt.want {
				t.Errorf("selectGlyphMaskHinting(%v, %v, cjk=%v, scale=%v) = %v, want %v",
					tt.fontSize, tt.matrix, tt.isCJK, ds, got, tt.want)
			}
		})
	}
}
