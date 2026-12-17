// Copyright 2026 The gogpu Authors
// SPDX-License-Identifier: MIT

package ggcanvas

import (
	"testing"
	"unsafe"

	"github.com/gogpu/gg"
	"github.com/gogpu/gpucontext"
)

// frameHookRenderContext implements gg's per-context GPU ops (gpuContextOps)
// for the canvas frame-hook test. It records BeginFrame and Flush calls and
// sends every draw operation to the CPU fallback.
type frameHookRenderContext struct {
	beginFrames int
	flushes     int
}

func (c *frameHookRenderContext) FillShape(gg.GPURenderTarget, gg.DetectedShape, *gg.Paint) error {
	return gg.ErrFallbackToCPU
}
func (c *frameHookRenderContext) StrokeShape(gg.GPURenderTarget, gg.DetectedShape, *gg.Paint) error {
	return gg.ErrFallbackToCPU
}
func (c *frameHookRenderContext) FillPath(gg.GPURenderTarget, *gg.Path, *gg.Paint) error {
	return gg.ErrFallbackToCPU
}
func (c *frameHookRenderContext) StrokePath(gg.GPURenderTarget, *gg.Path, *gg.Paint) error {
	return gg.ErrFallbackToCPU
}
func (c *frameHookRenderContext) DrawText(gg.GPURenderTarget, any, string, float64, float64, gg.RGBA, gg.Matrix, float64) error {
	return gg.ErrFallbackToCPU
}
func (c *frameHookRenderContext) DrawGlyphMaskText(gg.GPURenderTarget, any, string, float64, float64, gg.RGBA, gg.Matrix, float64) error {
	return gg.ErrFallbackToCPU
}
func (c *frameHookRenderContext) QueueImageDraw(gg.GPURenderTarget, []byte, uint64, int, int, int,
	float32, float32, float32, float32, float32, uint32, uint32, float32, float32, float32, float32) {
}
func (c *frameHookRenderContext) QueueGPUTextureDraw(gg.GPURenderTarget, gpucontext.TextureView, float32, float32, float32, float32, float32, uint32, uint32) {
}
func (c *frameHookRenderContext) QueueBaseLayer(gg.GPURenderTarget, gpucontext.TextureView, float32, float32, float32, float32, float32, uint32, uint32) {
}
func (c *frameHookRenderContext) Flush(gg.GPURenderTarget) error {
	c.flushes++
	return nil
}
func (c *frameHookRenderContext) SetClipRect(uint32, uint32, uint32, uint32) {}
func (c *frameHookRenderContext) ClearClipRect()                             {}
func (c *frameHookRenderContext) SetClipRRect(float32, float32, float32, float32, float32) {
}
func (c *frameHookRenderContext) ClearClipRRect()                 {}
func (c *frameHookRenderContext) SetClipPath(*gg.Path)            {}
func (c *frameHookRenderContext) ClearClipPath()                  {}
func (c *frameHookRenderContext) MarkFrameRendered()              {}
func (c *frameHookRenderContext) SetPipelineMode(gg.PipelineMode) {}
func (c *frameHookRenderContext) SetAntiAlias(bool)               {}
func (c *frameHookRenderContext) PendingCount() int               { return 0 }
func (c *frameHookRenderContext) Close()                          {}

func (c *frameHookRenderContext) BeginFrame() {
	c.beginFrames++
}

// frameHookAccelerator registers frameHookRenderContext as the accelerator's
// per-context GPU render context (GPURenderContextProvider).
type frameHookAccelerator struct {
	*renderTargetCaptureAccelerator
	rc *frameHookRenderContext
}

func (a *frameHookAccelerator) NewGPURenderContext() any { return a.rc }

// TestDrawStartsContextGPUFrameAndRenderDoesNot pins the P1-CANVAS-007 fix:
// Canvas.Draw is the canvas frame start and must call Context.BeginGPUFrame so
// the context's GPURenderSession drains completed command buffers (wgpu#460);
// Render must not reset the frame (RENDER-DIRECT-003 — a reset there would
// clear mid-frame CPU-fallback content on the final flush).
func TestDrawStartsContextGPUFrameAndRenderDoesNot(t *testing.T) {
	resetCanvasCache(t)
	gg.CloseAccelerator()
	rc := &frameHookRenderContext{}
	accelerator := &frameHookAccelerator{
		renderTargetCaptureAccelerator: &renderTargetCaptureAccelerator{},
		rc:                             rc,
	}
	if err := gg.RegisterAccelerator(accelerator); err != nil {
		t.Fatalf("RegisterAccelerator: %v", err)
	}
	t.Cleanup(gg.CloseAccelerator)

	canvas, err := New(newMockProvider(), 10, 10)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = canvas.Close() })

	if err := canvas.Draw(func(*gg.Context) {}); err != nil {
		t.Fatalf("Draw: %v", err)
	}
	if rc.beginFrames != 1 {
		t.Fatalf("context BeginFrame calls after Draw = %d, want 1", rc.beginFrames)
	}
	if err := canvas.Draw(func(*gg.Context) {}); err != nil {
		t.Fatalf("Draw: %v", err)
	}
	if rc.beginFrames != 2 {
		t.Fatalf("context BeginFrame calls after second Draw = %d, want 2", rc.beginFrames)
	}

	view := gpucontext.NewTextureView(unsafe.Pointer(new(int))) //nolint:gosec // non-nil opaque handle for routing test
	target := &mockRenderTarget{surfaceView: view, surfaceW: 10, surfaceH: 10}
	if err := canvas.Render(target); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if rc.flushes != 1 {
		t.Fatalf("context Flush calls = %d, want 1 (render did not use the per-context GPU path)", rc.flushes)
	}
	if rc.beginFrames != 2 {
		t.Errorf("context BeginFrame calls after Render = %d, want 2 (Render must not reset the frame)", rc.beginFrames)
	}
}
