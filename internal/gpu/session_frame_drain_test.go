//go:build !nogpu && !rust && !(js && wasm)

package gpu

import (
	"errors"
	"testing"

	gg "github.com/gogpu/gg"
	"github.com/gogpu/gputypes"
	"github.com/gogpu/wgpu"
)

// Regression coverage for completion-aware command-buffer release in
// GPURenderSession:
//
//   - command buffers appended per flush are tracked with their queue
//     submission index,
//   - drainCompleted frees ONLY completed submissions (Poll-gated) and clears
//     the backing-array Go pointers,
//   - multiple flushes within a frame are preserved (mid-frame buffers of the
//     current frame and in-flight previous submissions are not freed early),
//   - the old failure mode — prevCmdBufs only ever re-sliced with [:0] —
//     cannot retain hidden references anymore (drainCompletedAll clears).

// surfacePathOnce renders one stencil path directly through the surface
// encode/submit path (encodeSubmitSurface), which is the path the per-context
// Flush uses and the one whose submissions must be completion-drained.
func surfacePathOnce(t *testing.T, s *GPURenderSession, view *wgpu.TextureView) {
	t.Helper()
	surfacePathOnceDims(t, s, view, 128, 128)
}

// surfacePathOnceDims is surfacePathOnce with an explicit target size, so a
// test can flush at a resized target within the same frame.
func surfacePathOnceDims(t *testing.T, s *GPURenderSession, view *wgpu.TextureView, w, h uint32) {
	t.Helper()
	if err := s.ensureTexturesForView(view, w, h); err != nil {
		t.Fatalf("ensure textures: %v", err)
	}
	if err := s.ensureClipBindLayout(); err != nil {
		t.Fatalf("ensure clip bind layout: %v", err)
	}
	if err := s.ensurePipelines(); err != nil {
		t.Fatalf("ensure pipelines: %v", err)
	}
	stencilPaths := []StencilPathCommand{{
		Vertices: []float32{10, 10, 100, 10, 64, 100, 10, 10, 64, 100, 10, 10},
		Color:    [4]float32{1, 0, 0, 1},
		FillRule: gg.FillRuleNonZero,
	}}
	stencilRes, err := s.buildStencilResourcesBatch(stencilPaths, w, h)
	if err != nil {
		t.Fatalf("buildStencilResourcesBatch: %v", err)
	}
	if err := s.encodeSubmitSurface(view, w, h, nil, nil, nil, stencilRes, stencilPaths, nil, nil); err != nil {
		t.Fatalf("encodeSubmitSurface: %v", err)
	}
}

// TestDrainCompletedAllClearsBackingReferences proves the reslice-retention
// fix: after drainCompletedAll the backing arrays hold no live Go pointers.
func TestDrainCompletedAllClearsBackingReferences(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	tex, err := device.CreateTexture(&wgpu.TextureDescriptor{
		Label:         "session-drain-test",
		Size:          wgpu.Extent3D{Width: 128, Height: 128, DepthOrArrayLayers: 1},
		MipLevelCount: 1,
		SampleCount:   1,
		Dimension:     gputypes.TextureDimension2D,
		Format:        gputypes.TextureFormatBGRA8Unorm,
		Usage:         wgpu.TextureUsageRenderAttachment | wgpu.TextureUsageTextureBinding,
	})
	if err != nil {
		t.Fatalf("CreateTexture: %v", err)
	}
	view, err := device.CreateTextureView(tex, nil)
	if err != nil {
		t.Fatalf("CreateTextureView: %v", err)
	}

	surfacePathOnce(t, s, view)
	if len(s.prevCmdBufs) == 0 {
		t.Fatal("no tracked submissions after surface flush")
	}
	for _, e := range s.prevCmdBufs {
		if e.cb == nil {
			t.Fatal("nil command buffer tracked")
		}
	}
	s.drainCompletedAll()
	if len(s.prevCmdBufs) != 0 {
		t.Fatal("drainCompletedAll left entries")
	}
	assertNoStaleBacking(t, s)
}

// TestDrainCompletedFreesOnlyCompletedSubmissions submits several command
// buffers through the surface path and proves that drainCompleted releases
// exactly the entries under the queue's completed horizon ( nirvana-safe: it
// never frees beyond what Poll reports).
func TestDrainCompletedFreesOnlyCompletedSubmissions(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	tex, err := device.CreateTexture(&wgpu.TextureDescriptor{
		Label:         "session-drain-test",
		Size:          wgpu.Extent3D{Width: 128, Height: 128, DepthOrArrayLayers: 1},
		MipLevelCount: 1,
		SampleCount:   1,
		Dimension:     gputypes.TextureDimension2D,
		Format:        gputypes.TextureFormatBGRA8Unorm,
		Usage:         wgpu.TextureUsageRenderAttachment | wgpu.TextureUsageTextureBinding,
	})
	if err != nil {
		t.Fatalf("CreateTexture: %v", err)
	}
	view, err := device.CreateTextureView(tex, nil)
	if err != nil {
		t.Fatalf("CreateTextureView: %v", err)
	}
	s.SetSurfaceTarget(view, 128, 128)

	for i := 0; i < 3; i++ {
		surfacePathOnce(t, s, view)
	}
	if len(s.prevCmdBufs) != 3 {
		t.Fatalf("expected 3 tracked submissions, got %d", len(s.prevCmdBufs))
	}
	for i := 1; i < len(s.prevCmdBufs); i++ {
		if s.prevCmdBufs[i].subIdx <= s.prevCmdBufs[i-1].subIdx {
			t.Fatalf("submission indices not monotonic: %+v", s.prevCmdBufs)
		}
	}

	s.drainCompleted()
	if len(s.prevCmdBufs) != 0 {
		t.Fatalf("completed submissions retained: %d cmd bufs", len(s.prevCmdBufs))
	}
	assertNoStaleBacking(t, s)
}

// TestInFlightSubmissionNotFreedEarly pins the safety property: a submission
// index above the queue's completed index must survive drainCompleted. The
// noop HAL completes synchronously, so the test injects an artificial
// in-flight entry with a subIdx beyond the current completed index and
// asserts it survives the drain, then is freed once marked complete.
func TestInFlightSubmissionNotFreedEarly(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	tex, err := device.CreateTexture(&wgpu.TextureDescriptor{
		Label:         "session-drain-test",
		Size:          wgpu.Extent3D{Width: 128, Height: 128, DepthOrArrayLayers: 1},
		MipLevelCount: 1,
		SampleCount:   1,
		Dimension:     gputypes.TextureDimension2D,
		Format:        gputypes.TextureFormatBGRA8Unorm,
		Usage:         wgpu.TextureUsageRenderAttachment | wgpu.TextureUsageTextureBinding,
	})
	if err != nil {
		t.Fatalf("CreateTexture: %v", err)
	}
	view, err := device.CreateTextureView(tex, nil)
	if err != nil {
		t.Fatalf("CreateTextureView: %v", err)
	}
	s.SetSurfaceTarget(view, 128, 128)

	surfacePathOnce(t, s, view)
	if len(s.prevCmdBufs) != 1 {
		t.Fatalf("expected 1 tracked submission, got %d", len(s.prevCmdBufs))
	}

	// Artificially raise the retained entry above the completion horizon:
	// the HAL cannot have completed a submission index it never issued.
	future := s.prevCmdBufs[0].subIdx + 1_000_000
	s.prevCmdBufs[0].subIdx = future

	completed := queue.Poll()
	s.drainCompleted()
	if len(s.prevCmdBufs) != 1 || s.prevCmdBufs[0].subIdx != future {
		t.Fatalf("in-flight submission dropped early: completed=%d retained=%+v", completed, s.prevCmdBufs)
	}

	// Now bring it under the completion horizon: drain must free it.
	s.prevCmdBufs[0].subIdx = completed
	s.drainCompleted()
	if len(s.prevCmdBufs) != 0 {
		t.Fatal("retained entry not freed once completed")
	}
}

// TestMultiFlushFrameBounded proves the leak fix over N frames: without the
// completion-aware drain, prevCmdBufs grew by one entry per flush forever.
// Here, two flushes per frame across many frames must keep retention bounded
// by the current frame's entries after the frame boundary drain.
func TestMultiFlushFrameBounded(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	tex, err := device.CreateTexture(&wgpu.TextureDescriptor{
		Label:         "session-drain-test",
		Size:          wgpu.Extent3D{Width: 128, Height: 128, DepthOrArrayLayers: 1},
		MipLevelCount: 1,
		SampleCount:   1,
		Dimension:     gputypes.TextureDimension2D,
		Format:        gputypes.TextureFormatBGRA8Unorm,
		Usage:         wgpu.TextureUsageRenderAttachment | wgpu.TextureUsageTextureBinding,
	})
	if err != nil {
		t.Fatalf("CreateTexture: %v", err)
	}
	view, err := device.CreateTextureView(tex, nil)
	if err != nil {
		t.Fatalf("CreateTextureView: %v", err)
	}
	s.SetSurfaceTarget(view, 128, 128)

	const frames = 50
	const flushesPerFrame = 2
	for f := 0; f < frames; f++ {
		for i := 0; i < flushesPerFrame; i++ {
			surfacePathOnce(t, s, view)
		}
		// Frame boundary through the production hook, not a direct drain call:
		// the test must fail if BeginFrame stops draining completed buffers.
		// The noop HAL completes synchronously, so retention must return to
		// zero at every boundary — any other count is the old leak.
		s.BeginFrame()
		if r := len(s.prevCmdBufs); r != 0 {
			t.Fatalf("frame boundary retained completed submissions: %d at frame %d", r, f)
		}
	}
	s.BeginFrame()
	if len(s.prevCmdBufs) != 0 {
		t.Fatalf("final retention: %d", len(s.prevCmdBufs))
	}
}

// createRenderTextureView allocates a render-attachment texture and returns
// its view for the given dimensions.
func createRenderTextureView(t *testing.T, device *wgpu.Device, w, h uint32) *wgpu.TextureView {
	t.Helper()
	tex, err := device.CreateTexture(&wgpu.TextureDescriptor{
		Label:         "session-drain-test",
		Size:          wgpu.Extent3D{Width: w, Height: h, DepthOrArrayLayers: 1},
		MipLevelCount: 1,
		SampleCount:   1,
		Dimension:     gputypes.TextureDimension2D,
		Format:        gputypes.TextureFormatBGRA8Unorm,
		Usage:         wgpu.TextureUsageRenderAttachment | wgpu.TextureUsageTextureBinding,
	})
	if err != nil {
		t.Fatalf("CreateTexture: %v", err)
	}
	view, err := device.CreateTextureView(tex, nil)
	if err != nil {
		t.Fatalf("CreateTextureView: %v", err)
	}
	return view
}

// assertNoStaleBacking asserts that no live command-buffer pointer survives in
// the backing array behind the logical length (a clear() must have zeroed it),
// so allocator reuse cannot keep a freed submission reachable.
func assertNoStaleBacking(t *testing.T, s *GPURenderSession) {
	t.Helper()
	tail := s.prevCmdBufs[:cap(s.prevCmdBufs)]
	for i := len(s.prevCmdBufs); i < len(tail); i++ {
		if tail[i].cb != nil {
			t.Fatalf("stale command buffer behind length at backing index %d", i)
		}
	}
}

// TestResizeBetweenFlushesKeepsPairing pins the invariant that every tracked
// submission keeps its command buffer and its queue submission index together.
// The render target is resized between two flushes of the same frame, which
// exercises the ensureTexturesForView drain branch: no stale entry may survive
// the resize, and the Poll-gated drain must still retain an in-flight index.
//
// Before the unification into pendingCmdBuf the resize branch re-sliced the
// command-buffer slice to [:0] while leaving the parallel index slice intact,
// so the two arrays drifted apart (index i then belonged to a different
// submission). This test fails on that drift.
func TestResizeBetweenFlushesKeepsPairing(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	view1 := createRenderTextureView(t, device, 128, 128)
	s.SetSurfaceTarget(view1, 128, 128)
	surfacePathOnce(t, s, view1)

	// First flush: exactly one paired submission.
	if len(s.prevCmdBufs) == 0 {
		t.Fatal("no tracked submission after surface flush")
	}
	for i, e := range s.prevCmdBufs {
		if e.cb == nil {
			t.Fatalf("entry %d: nil command buffer", i)
		}
		if e.subIdx == 0 {
			t.Fatalf("entry %d: zero submission index", i)
		}
		if i > 0 && e.subIdx <= s.prevCmdBufs[i-1].subIdx {
			t.Fatalf("submission indices not monotonic: %+v", s.prevCmdBufs)
		}
	}

	// Raise the retained index above the completion horizon, then resize. The
	// resize path drains the queue (WaitIdle) and must drop the buffer and its
	// index together — leaving the index behind is the drift bug.
	future := s.prevCmdBufs[0].subIdx + 1_000_000
	s.prevCmdBufs[0].subIdx = future

	view2 := createRenderTextureView(t, device, 96, 96)
	if err := s.ensureTexturesForView(view2, 96, 96); err != nil {
		t.Fatalf("ensureTexturesForView resize: %v", err)
	}

	if len(s.prevCmdBufs) != 0 {
		t.Fatalf("stale submissions survived the resize: %+v", s.prevCmdBufs)
	}
	assertNoStaleBacking(t, s)

	// Flush again at the new size: the list must be rebuilt with fresh pairs.
	surfacePathOnceDims(t, s, view2, 96, 96)
	if len(s.prevCmdBufs) != 1 {
		t.Fatalf("expected 1 tracked submission after second flush, got %d", len(s.prevCmdBufs))
	}
	if e := s.prevCmdBufs[0]; e.cb == nil || e.subIdx == 0 {
		t.Fatalf("second-flush entry not paired: cb=%v subIdx=%d", e.cb, e.subIdx)
	}

	// Poll-gated drain keeps an in-flight index (the same guarantee
	// TestInFlightSubmissionNotFreedEarly pins, checked here on the post-resize
	// list).
	inflight := s.prevCmdBufs[0].subIdx + 1_000_000
	s.prevCmdBufs[0].subIdx = inflight
	completed := queue.Poll()
	s.drainCompleted()
	if len(s.prevCmdBufs) != 1 || s.prevCmdBufs[0].subIdx != inflight {
		t.Fatalf("in-flight submission dropped early: completed=%d retained=%+v", completed, s.prevCmdBufs)
	}
	s.prevCmdBufs[0].subIdx = completed
	s.drainCompleted()
	if len(s.prevCmdBufs) != 0 {
		t.Fatalf("retained entry not freed once completed: %d", len(s.prevCmdBufs))
	}
	assertNoStaleBacking(t, s)
}

// TestBeginFrameDrainsCompleted pins the frame-boundary wiring of both
// BeginFrame entry points: a completed submission is released at the next
// frame boundary and an in-flight one survives it. The drain must stay wired
// into the production hooks, not merely be callable from tests.
func TestBeginFrameDrainsCompleted(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	view := createRenderTextureView(t, device, 128, 128)
	s.SetSurfaceTarget(view, 128, 128)
	surfacePathOnce(t, s, view)
	if len(s.prevCmdBufs) != 1 {
		t.Fatalf("expected 1 tracked submission, got %d", len(s.prevCmdBufs))
	}

	// In-flight submission survives the session frame boundary.
	s.prevCmdBufs[0].subIdx = queue.Poll() + 1_000_000
	s.BeginFrame()
	if len(s.prevCmdBufs) != 1 {
		t.Fatal("BeginFrame freed an in-flight submission")
	}

	// Once completed, the context hook releases it.
	s.prevCmdBufs[0].subIdx = queue.Poll()
	rc := &GPURenderContext{session: s}
	rc.BeginFrame()
	if len(s.prevCmdBufs) != 0 {
		t.Fatalf("context BeginFrame retained completed submissions: %d", len(s.prevCmdBufs))
	}
	assertNoStaleBacking(t, s)
}

// TestWaitIdleFailureRetainsResources is the negative control for the WaitIdle
// error path in the P1 review finding: when the wait does not confirm GPU
// completion, no command buffer may be freed and no texture may be destroyed
// (FreeCommandBuffer's contract requires completion). It exercises the three
// native callers that free-all after a wait — the resize drain in
// ensureTexturesForView, SetSurfaceTarget, and Destroy — and proves the
// teardown stays retryable once a later wait succeeds.
func TestWaitIdleFailureRetainsResources(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)

	view1 := createRenderTextureView(t, device, 128, 128)
	s.SetSurfaceTarget(view1, 128, 128)
	surfacePathOnce(t, s, view1)
	if len(s.prevCmdBufs) != 1 {
		t.Fatalf("expected 1 tracked submission, got %d", len(s.prevCmdBufs))
	}
	msaaBefore := s.textures.msaaTex
	if msaaBefore == nil {
		t.Fatal("expected shared textures after the first flush")
	}

	injected := errors.New("injected WaitIdle failure")
	s.waitIdle = func() error { return injected }

	// 1. Resize: the drain must refuse the resize, not free the pending
	// buffer or destroy the textures its in-flight pass may reference.
	view2 := createRenderTextureView(t, device, 96, 96)
	err := s.ensureTexturesForView(view2, 96, 96)
	if !errors.Is(err, injected) {
		t.Fatalf("resize error = %v, want the injected WaitIdle failure", err)
	}
	assertDrainFailureRetained(t, s, msaaBefore, 128, 128)

	// 2. Mode/size change: the target switch is refused for the same reason,
	// so the previous surface state stays self-consistent.
	s.SetSurfaceTarget(view2, 96, 96)
	if s.surfaceView != view1 || s.surfaceWidth != 128 || s.surfaceHeight != 128 {
		t.Fatalf("surface state changed on failed drain: view=%p %dx%d",
			s.surfaceView, s.surfaceWidth, s.surfaceHeight)
	}
	assertDrainFailureRetained(t, s, msaaBefore, 128, 128)

	// 3. Teardown: destroys nothing while completion is unconfirmed.
	s.Destroy()
	assertDrainFailureRetained(t, s, msaaBefore, 128, 128)

	// 4. The teardown is retryable: with a working wait it completes and
	// releases what the failed attempt retained.
	s.waitIdle = device.WaitIdle
	s.Destroy()
	if len(s.prevCmdBufs) != 0 {
		t.Fatalf("retried Destroy retained %d command buffers", len(s.prevCmdBufs))
	}
	if s.textures.msaaTex != nil {
		t.Fatal("retried Destroy retained textures")
	}
	assertNoStaleBacking(t, s)
}

// assertDrainFailureRetained asserts the failed-drain invariants: the pending
// submission is still tracked with its pairing intact and the shared textures
// are the untouched originals at their original size. Freeing a command
// buffer always drops its entry from prevCmdBufs, so a retained list means no
// FreeCommandBuffer call happened on this path.
func assertDrainFailureRetained(t *testing.T, s *GPURenderSession, msaaBefore *wgpu.Texture, wantW, wantH uint32) {
	t.Helper()
	if len(s.prevCmdBufs) != 1 {
		t.Fatalf("pending submissions not retained: %d", len(s.prevCmdBufs))
	}
	if e := s.prevCmdBufs[0]; e.cb == nil || e.subIdx == 0 {
		t.Fatalf("retained entry lost its pairing: cb=%v subIdx=%d", e.cb, e.subIdx)
	}
	if s.textures.msaaTex != msaaBefore {
		t.Fatal("shared textures were replaced or destroyed on a failed drain")
	}
	if s.textures.width != wantW || s.textures.height != wantH {
		t.Fatalf("texture size changed on failed drain: %dx%d", s.textures.width, s.textures.height)
	}
}

// TestBeginFrameReleasesDeferredResources proves the ADR-056 release half is
// wired into the per-context frame boundary. Shared-encoder frames (gogpu/ui,
// and ggcanvas with a borrowed encoder) cannot release per-frame bind groups or
// per-call depth-clip buffers when the render call returns — the caller's
// encoder is submitted afterwards — so they defer them to the next frame
// boundary. TestBeginFrameDrainsCompleted pins only the command-buffer drain;
// without this hook the deferred slices grew by one frame's entries per frame
// on every shared-encoder path, because GPURenderContext.BeginFrame called
// drainCompleted alone.
func TestBeginFrameReleasesDeferredResources(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	dcr := &DepthClipResources{
		owned:    true,
		vertBuf:  createNoopBuffer(t, device, 256, gputypes.BufferUsageVertex, false),
		coverBuf: createNoopBuffer(t, device, 256, gputypes.BufferUsageVertex, false),
	}
	// A zero-value BindGroup has no HAL impl and Release is a documented no-op;
	// it still occupies the deferred slice so the clearing is observable.
	bg := &wgpu.BindGroup{}
	s.pendingBindGroupRelease = append(s.pendingBindGroupRelease, bg)
	s.pendingDepthClipRelease = append(s.pendingDepthClipRelease, dcr)

	rc := &GPURenderContext{session: s}
	rc.BeginFrame()

	if len(s.pendingBindGroupRelease) != 0 {
		t.Fatalf("pendingBindGroupRelease retained %d entries after BeginFrame", len(s.pendingBindGroupRelease))
	}
	if len(s.pendingDepthClipRelease) != 0 {
		t.Fatalf("pendingDepthClipRelease retained %d entries after BeginFrame", len(s.pendingDepthClipRelease))
	}
	assertNoStalePointerBacking(t, "pendingBindGroupRelease", s.pendingBindGroupRelease)
	assertNoStalePointerBacking(t, "pendingDepthClipRelease", s.pendingDepthClipRelease)
	if dcr.vertBuf != nil || dcr.coverBuf != nil {
		t.Fatalf("owned depth-clip buffers not released at the frame boundary: vert=%v cover=%v", dcr.vertBuf, dcr.coverBuf)
	}
}

// assertNoStalePointerBacking asserts that no released pointer survives in the
// backing array behind the logical length of a cleaned-up slice (P3-GPU-054):
// a bare [:0] reslice keeps the entries reachable from the array.
func assertNoStalePointerBacking[T any](t *testing.T, name string, slice []*T) {
	t.Helper()
	tail := slice[:cap(slice)]
	for i := len(slice); i < len(tail); i++ {
		if tail[i] != nil {
			t.Fatalf("%s: stale pointer behind length at backing index %d", name, i)
		}
	}
}

// TestReleasePendingBindGroupsClearsBacking pins P3-GPU-054: the deferred
// bind-group release drops the released pointers from the backing array too,
// not only from the length. Before the fix the slice kept the largest frame's
// capacity with the released *wgpu.BindGroup pointers still reachable.
func TestReleasePendingBindGroupsClearsBacking(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	defer s.Destroy()

	// A zero-value BindGroup has no HAL impl and Release is a documented no-op;
	// it still occupies the slice so the clearing is observable.
	s.pendingBindGroupRelease = append(s.pendingBindGroupRelease, &wgpu.BindGroup{}, &wgpu.BindGroup{})
	s.releasePendingBindGroups()

	if len(s.pendingBindGroupRelease) != 0 {
		t.Fatalf("pendingBindGroupRelease retained %d entries", len(s.pendingBindGroupRelease))
	}
	assertNoStalePointerBacking(t, "pendingBindGroupRelease", s.pendingBindGroupRelease)
}

// TestDestroyStencilPoolSkipsNilAndClearsBacking pins the paired cleanup in
// destroyPersistentBuffers: a pool slot left nil by a failed
// buildStencilResourcesBatch must not panic on Destroy, and the backing array
// is cleared behind the length.
func TestDestroyStencilPoolSkipsNilAndClearsBacking(t *testing.T) {
	device, queue, cleanup := createNoopDevice(t)
	defer cleanup()
	s := NewGPURenderSession(device, queue, 1)
	s.stencilBufPool = append(s.stencilBufPool, nil, &stencilCoverBuffers{})

	s.Destroy()

	if len(s.stencilBufPool) != 0 {
		t.Fatalf("stencilBufPool retained %d entries after Destroy", len(s.stencilBufPool))
	}
	assertNoStalePointerBacking(t, "stencilBufPool", s.stencilBufPool)
}
