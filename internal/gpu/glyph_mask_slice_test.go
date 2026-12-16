package gpu

import "testing"

func TestSliceGlyphMaskResourcesCountsNonEmptyBatches(t *testing.T) {
	s := &GPURenderSession{}
	combined := &glyphMaskFrameResources{
		drawCalls: []glyphMaskDrawCall{{indexCount: 1}, {indexCount: 2}},
	}
	batches := []GlyphMaskBatch{
		{Quads: []GlyphMaskQuad{{}}},
		{},
		{Quads: []GlyphMaskQuad{{}}},
	}
	got := s.sliceGlyphMaskResources(combined, batches, 1, 2)
	if got == nil || len(got.drawCalls) != 1 || got.drawCalls[0].indexCount != 2 {
		t.Fatalf("window = %+v", got)
	}
	if s.sliceGlyphMaskResources(combined, batches, 1, 1) != nil {
		t.Fatal("empty window returned resources")
	}
}
