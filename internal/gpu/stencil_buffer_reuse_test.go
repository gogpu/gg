//go:build !nogpu && !rust && !(js && wasm)

package gpu

import (
	"testing"

	gg "github.com/gogpu/gg"
)

func TestStencilBuffersReuseCapacity(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()
	if err := s.ensureClipBindLayout(); err != nil {
		t.Fatalf("ensure clip bind layout: %v", err)
	}
	if err := s.ensurePipelines(); err != nil {
		t.Fatalf("ensure pipelines: %v", err)
	}

	small := []StencilPathCommand{stencilPath(6)}
	first, err := s.buildStencilResourcesBatch(small, 128, 128)
	if err != nil {
		t.Fatalf("first batch: %v", err)
	}
	fan, cover := first[0].fanVertBuf, first[0].coverVertBuf
	fill, paint := first[0].stencilUniBuf, first[0].coverUniBuf
	fillBG, paintBG := first[0].stencilBindGroup, first[0].coverBindGroup

	grown, err := s.buildStencilResourcesBatch([]StencilPathCommand{stencilPath(64)}, 128, 128)
	if err != nil {
		t.Fatalf("grown batch: %v", err)
	}
	if grown[0].fanVertBuf == fan {
		t.Fatal("fan buffer was kept for a path larger than its capacity")
	}
	if grown[0].coverVertBuf != cover || grown[0].stencilUniBuf != fill || grown[0].coverUniBuf != paint {
		t.Fatal("cover or uniform buffer was recreated")
	}
	if grown[0].stencilBindGroup != fillBG || grown[0].coverBindGroup != paintBG {
		t.Fatal("bind group was recreated")
	}

	again, err := s.buildStencilResourcesBatch(small, 64, 64)
	if err != nil {
		t.Fatalf("third batch: %v", err)
	}
	if again[0].fanVertBuf != grown[0].fanVertBuf {
		t.Fatal("fan buffer was recreated for a path that fits")
	}
	if again[0].stencilUniBuf != fill || again[0].coverBindGroup != paintBG {
		t.Fatal("uniform resources changed after a fitting rewrite")
	}
}

func stencilPath(pairs int) StencilPathCommand {
	verts := make([]float32, pairs*2)
	for i := range verts {
		verts[i] = float32(i)
	}
	return StencilPathCommand{
		Vertices:  verts,
		CoverQuad: [12]float32{0, 0, 10, 0, 10, 10, 0, 0, 10, 10, 0, 10},
		Color:     [4]float32{1, 0, 0, 1},
		FillRule:  gg.FillRuleNonZero,
	}
}
