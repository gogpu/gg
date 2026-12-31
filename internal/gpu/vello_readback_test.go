//go:build !nogpu

package gpu

import (
	"testing"

	"github.com/gogpu/gputypes"
	"github.com/gogpu/wgpu"
)

// Every buffer copied to staging by logPipelineDiagnostics needs COPY_SRC,
// even when its primary use is storage or CPU upload.
func TestVelloDiagnosticReadbackUsage(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	d := NewVelloComputeDispatcher(device, queue)
	d.initialized = true // test allocation without compiling compute pipelines
	cfg := VelloComputeConfig{
		WidthInTiles: 4, HeightInTiles: 4, TargetWidth: 64, TargetHeight: 64,
		NumDrawObj: 1, NumPaths: 1, NumLines: 3,
	}
	bufs, err := d.AllocateBuffers(cfg, make([]uint32, 64), make([]uint32, 15), make([]uint32, 8), 3, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DestroyBuffers(bufs)
	for name, b := range map[string]*wgpu.Buffer{
		"scene": bufs.Scene, "draw monoids": bufs.DrawMonoids,
		"lines": bufs.Lines, "paths": bufs.Paths, "tiles": bufs.Tiles,
		"bump": bufs.BumpAlloc, "PTCL": bufs.PTCL, "segments": bufs.Segments,
		"output": bufs.Output,
	} {
		if b.Usage()&gputypes.BufferUsageCopySrc == 0 {
			t.Errorf("%s cannot be copied to staging", name)
		}
	}
}
