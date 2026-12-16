//go:build !nogpu

package gpu

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"unsafe"

	"github.com/gogpu/gg"
	"github.com/gogpu/gputypes"
	"github.com/gogpu/wgpu"
)

// StencilRenderer manages GPU resources for stencil-then-cover path rendering.
// It creates and maintains MSAA color, stencil, and resolve textures that are
// resized automatically when the surface dimensions change.
//
// The stencil-then-cover algorithm (OpenGL Red Book / NV_path_rendering / Skia Ganesh)
// renders arbitrary paths in two passes within a single render pass:
//
//	Pass 1 (Stencil Fill): Triangle fan from an anchor point fills the stencil buffer
//	  with winding number increments. Non-zero or even-odd rules determine inside/outside.
//	Pass 2 (Cover): A bounding quad reads the stencil buffer and writes the fill color
//	  to the MSAA color attachment for pixels with non-zero stencil values.
//
// Both passes execute in a single render pass via pipeline switching. The MSAA color
// attachment resolves to the single-sample resolve texture, which can be read back
// to the CPU via CopySrc usage.
type StencilRenderer struct {
	device      *wgpu.Device
	queue       *wgpu.Queue
	sampleCount uint32 // MSAA sample count (4 or 1), from GPUShared

	// Shared MSAA color + depth/stencil + resolve textures.
	textures textureSet

	// Shader modules for stencil-then-cover rendering.
	stencilFillShader *wgpu.ShaderModule
	coverShader       *wgpu.ShaderModule

	// Bind group layout and pipeline layouts shared by both passes.
	uniformLayout     *wgpu.BindGroupLayout
	stencilPipeLayout *wgpu.PipelineLayout
	coverPipeLayout   *wgpu.PipelineLayout

	// clipBindLayout is the shared @group(1) bind group layout for RRect clip.
	// Set by the session before createPipelines. Only the cover pipeline needs
	// it (stencil fill has no color output, so clip is irrelevant there).
	clipBindLayout *wgpu.BindGroupLayout
	// coverPipeLayoutHasClip tracks whether coverPipeLayout was created with
	// clipBindLayout included. If clip is set after creation, pipelines must
	// be recreated to avoid SetBindGroup(1) crashes on AMD/NVIDIA.
	coverPipeLayoutHasClip bool

	// fallbackClipLayout is the built-in @group(1) clip layout used when no
	// session layout was attached before createPipelines (direct renderer use,
	// e.g. the render/readback path). The cover shader always declares the clip
	// uniform, so a pipeline layout without @group(1) is invalid — naga v0.22+
	// rejects the mismatch at MSL compile on Metal.
	fallbackClipLayout *wgpu.BindGroupLayout
	fallbackClipBuf    *wgpu.Buffer
	fallbackClipBG     *wgpu.BindGroup

	// Render pipelines.
	// nonZeroStencilPipeline implements the non-zero winding fill rule:
	// front faces increment stencil, back faces decrement.
	nonZeroStencilPipeline *wgpu.RenderPipeline

	// evenOddStencilPipeline implements the even-odd fill rule:
	// both front and back faces invert the stencil value.
	evenOddStencilPipeline *wgpu.RenderPipeline

	// nonZeroCoverPipeline draws the fill color where stencil != 0,
	// then resets stencil to zero via PassOp. Shared by both fill rules.
	nonZeroCoverPipeline *wgpu.RenderPipeline

	// GPU-CLIP-003a: depth-clipped pipeline variants for depth-based clipping.
	// These use DepthCompare=GreaterEqual to restrict stencil/cover rendering
	// to only pixels where the depth clip geometry wrote Z=0.0.
	// Created lazily by ensureDepthClipPipelines().
	pipelineWithDepthClipNZ    *wgpu.RenderPipeline // non-zero stencil fill + depth test
	pipelineWithDepthClipEO    *wgpu.RenderPipeline // even-odd stencil fill + depth test
	pipelineWithDepthClipCover *wgpu.RenderPipeline // cover + depth test
}

// NewStencilRenderer creates a new StencilRenderer with the given device, queue,
// and MSAA sample count. Textures are not allocated until EnsureTextures is
// called with the desired dimensions.
func NewStencilRenderer(device *wgpu.Device, queue *wgpu.Queue, sampleCount uint32) *StencilRenderer {
	return &StencilRenderer{
		device:      device,
		queue:       queue,
		sampleCount: sampleCount,
	}
}

// SetClipBindLayout sets the bind group layout for the @group(1) RRect clip
// uniform. Must be called before createPipelines. The layout is owned by the
// session and must not be destroyed by the renderer.
func (sr *StencilRenderer) SetClipBindLayout(layout *wgpu.BindGroupLayout) {
	sr.clipBindLayout = layout
}

// coverClipLayout returns the @group(1) layout the cover pipelines must use:
// the session-attached layout when present, otherwise the built-in no-clip
// fallback, created on demand.
func (sr *StencilRenderer) coverClipLayout() (*wgpu.BindGroupLayout, error) {
	if sr.clipBindLayout != nil {
		return sr.clipBindLayout, nil
	}
	if err := sr.ensureFallbackClipGroup(); err != nil {
		return nil, fmt.Errorf("create fallback clip group: %w", err)
	}
	return sr.fallbackClipLayout, nil
}

// ensureFallbackClipGroup creates the built-in @group(1) clip layout with its
// no-clip uniform and bind group. It is used when no session layout was
// attached before createPipelines: the cover shader always declares the clip
// uniform, so every cover pipeline needs the group in its layout, and every
// cover draw needs a bind group bound at index 1.
func (sr *StencilRenderer) ensureFallbackClipGroup() error {
	if sr.fallbackClipBG != nil {
		return nil
	}
	layout, err := sr.device.CreateBindGroupLayout(&wgpu.BindGroupLayoutDescriptor{
		Label: "stencil_cover_clip_fallback_layout",
		Entries: []gputypes.BindGroupLayoutEntry{
			{
				Binding:    0,
				Visibility: gputypes.ShaderStageFragment,
				Buffer:     &gputypes.BufferBindingLayout{Type: gputypes.BufferBindingTypeUniform, MinBindingSize: clipParamsSize},
			},
		},
	})
	if err != nil {
		return err
	}
	buf, err := sr.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "stencil_cover_clip_fallback_uniform",
		Size:  clipParamsSize,
		Usage: gputypes.BufferUsageUniform | gputypes.BufferUsageCopyDst,
	})
	if err != nil {
		layout.Release()
		return err
	}
	if err := sr.queue.WriteBuffer(buf, 0, NoClipParams().Bytes()); err != nil {
		buf.Release()
		layout.Release()
		return err
	}
	bg, err := sr.device.CreateBindGroup(&wgpu.BindGroupDescriptor{
		Label:  "stencil_cover_clip_fallback_bind",
		Layout: layout,
		Entries: []wgpu.BindGroupEntry{
			{Binding: 0, Buffer: buf, Offset: 0, Size: clipParamsSize},
		},
	})
	if err != nil {
		buf.Release()
		layout.Release()
		return err
	}
	sr.fallbackClipLayout = layout
	sr.fallbackClipBuf = buf
	sr.fallbackClipBG = bg
	return nil
}

// EnsureTextures creates or recreates the MSAA color, stencil, and resolve textures
// if the requested dimensions differ from the current size. If dimensions match the
// current textures, this is a no-op.
//
// On resize, existing textures are destroyed before creating new ones to avoid
// GPU memory leaks. Returns an error if any texture or view creation fails;
// in that case, partially created resources are cleaned up.
func (sr *StencilRenderer) EnsureTextures(width, height uint32) error {
	return sr.textures.ensureTextures(sr.device, width, height, "stencil", sr.sampleCount)
}

// Destroy releases all GPU resources held by the renderer: pipelines, shaders,
// layouts, textures, and views. Safe to call multiple times or on a renderer
// with no allocated resources. After Destroy, createPipelines and EnsureTextures
// must be called again before rendering.
func (sr *StencilRenderer) Destroy() {
	sr.destroyPipelines()
	sr.destroyTextures()
}

// destroyTextures releases all texture views and textures, resetting dimensions to zero.
func (sr *StencilRenderer) destroyTextures() {
	sr.textures.destroyTextures()
}

// RenderPassDescriptor returns a configured render pass descriptor for
// stencil-then-cover rendering. The descriptor sets up:
//
//   - Color attachment: MSAA color texture with resolve to single-sample target.
//     LoadOp is Clear (transparent black) to start with a clean canvas.
//     StoreOp is Store to trigger MSAA resolve.
//
//   - Depth/stencil attachment: Stencil cleared to 0 at pass start, discarded at
//     pass end (stencil data is transient within the pass). Depth is unused but
//     must be configured; it is cleared to 1.0 and discarded.
//
// EnsureTextures must be called before this method. Returns nil if textures
// have not been allocated.
func (sr *StencilRenderer) RenderPassDescriptor() *wgpu.RenderPassDescriptor {
	if sr.textures.msaaView == nil || sr.textures.stencilView == nil || sr.textures.resolveView == nil {
		return nil
	}
	return &wgpu.RenderPassDescriptor{
		Label: "stencil_cover_pass",
		ColorAttachments: []wgpu.RenderPassColorAttachment{
			{
				View:          sr.textures.msaaView,
				ResolveTarget: sr.textures.resolveView,
				LoadOp:        gputypes.LoadOpClear,
				StoreOp:       gputypes.StoreOpStore,
				ClearValue:    gputypes.Color{R: 0, G: 0, B: 0, A: 0},
			},
		},
		DepthStencilAttachment: &wgpu.RenderPassDepthStencilAttachment{
			View:              sr.textures.stencilView,
			DepthLoadOp:       gputypes.LoadOpClear,
			DepthStoreOp:      gputypes.StoreOpDiscard,
			DepthClearValue:   1.0,
			StencilLoadOp:     gputypes.LoadOpClear,
			StencilStoreOp:    gputypes.StoreOpDiscard,
			StencilClearValue: 0,
		},
	}
}

// ResolveTexture returns the single-sample resolve target texture.
// This texture contains the final rendered output after MSAA resolve and
// has CopySrc usage for GPU-to-CPU readback.
// Returns nil if textures have not been allocated via EnsureTextures.
func (sr *StencilRenderer) ResolveTexture() *wgpu.Texture {
	return sr.textures.resolveTex
}

// Size returns the current texture dimensions. Returns (0, 0) if textures
// have not been allocated.
func (sr *StencilRenderer) Size() (uint32, uint32) {
	return sr.textures.width, sr.textures.height
}

// stencilCoverBuffers holds all GPU buffers and bind groups for a single
// stencil-then-cover render pass. Buffers are grow-only: a later path rewrites
// them when the new data fits. Bind groups are recreated when the uniform
// layout changes. destroy releases everything.
type stencilCoverBuffers struct {
	fanVertBuf       *wgpu.Buffer
	coverVertBuf     *wgpu.Buffer
	stencilUniBuf    *wgpu.Buffer
	coverUniBuf      *wgpu.Buffer
	stencilBindGroup *wgpu.BindGroup
	coverBindGroup   *wgpu.BindGroup
	uniformLayout    *wgpu.BindGroupLayout
	fanVertexCount   uint32
}

// destroy releases all GPU resources.
func (b *stencilCoverBuffers) destroy() {
	if b.coverBindGroup != nil {
		b.coverBindGroup.Release()
	}
	if b.stencilBindGroup != nil {
		b.stencilBindGroup.Release()
	}
	if b.coverUniBuf != nil {
		b.coverUniBuf.Release()
	}
	if b.stencilUniBuf != nil {
		b.stencilUniBuf.Release()
	}
	if b.coverVertBuf != nil {
		b.coverVertBuf.Release()
	}
	if b.fanVertBuf != nil {
		b.fanVertBuf.Release()
	}
}

// RenderPath renders a filled path using the stencil-then-cover algorithm.
//
// The algorithm works in two passes within a single render pass:
//
//  1. Stencil fill: Tessellate the path into triangle fan vertices and draw them
//     with the stencil fill pipeline. The fill rule determines stencil operations:
//     - NonZero: front faces increment, back faces decrement (winding number).
//     - EvenOdd: both faces invert the stencil value (parity count).
//
//  2. Cover: Draw a bounding quad with the cover pipeline. Only pixels with
//     non-zero stencil values pass the stencil test and receive the fill color.
//     PassOp=Zero resets the stencil buffer for subsequent paths.
//
// After the render pass, the MSAA color attachment resolves to the single-sample
// resolve texture. The resolve texture is then copied to a staging buffer for
// CPU readback. Pixel data is converted from BGRA (GPU format) to RGBA and
// written to target.Data.
//
// Returns nil for empty paths (no triangles after tessellation).
func (sr *StencilRenderer) RenderPath(target gg.GPURenderTarget, path *gg.Path, color gg.RGBA, fillRule gg.FillRule) error {
	w, h := uint32(target.Width), uint32(target.Height) //nolint:gosec // dimensions always fit uint32

	if err := sr.ensureReady(w, h); err != nil {
		return err
	}

	// Tessellate path into fan triangles.
	tess := NewFanTessellator()
	tess.TessellatePath(path)
	fanVerts := tess.Vertices()
	if len(fanVerts) == 0 {
		return nil // empty path, nothing to render
	}

	// Create GPU buffers and bind groups for the render pass.
	// RenderPath accepts straight alpha; the buffer builder shares the
	// premultiplied color contract used by queued StencilPathCommands.
	premul := [4]float32{
		float32(color.R * color.A), float32(color.G * color.A),
		float32(color.B * color.A), float32(color.A),
	}
	bufs, err := sr.ensureRenderBuffers(nil, w, h, fanVerts, tess.CoverQuad(), premul)
	if err != nil {
		return err
	}
	defer bufs.destroy()

	// Encode, submit, and read back pixels.
	return sr.encodeAndReadback(w, h, bufs, target, fillRule)
}

// ensureReady ensures textures and pipelines are created for the given dimensions.
func (sr *StencilRenderer) ensureReady(w, h uint32) error {
	if err := sr.EnsureTextures(w, h); err != nil {
		return fmt.Errorf("ensure textures: %w", err)
	}
	if sr.nonZeroStencilPipeline == nil {
		if err := sr.createPipelines(); err != nil {
			return fmt.Errorf("create pipelines: %w", err)
		}
	}
	return nil
}

// ensureRenderBuffers creates or reuses buffers for one stencil-then-cover
// path. color is already premultiplied. A nil existing value allocates a new
// set. Vertex buffers grow when the new path does not fit; uniform buffers
// stay and are rewritten. Pass existing back on the next frame.
func (sr *StencilRenderer) ensureRenderBuffers(
	existing *stencilCoverBuffers,
	w, h uint32, fanVerts []float32, coverQuad [12]float32, color [4]float32,
) (*stencilCoverBuffers, error) {
	b := existing
	if b == nil {
		b = &stencilCoverBuffers{}
	}
	b.fanVertexCount = uint32(len(fanVerts) / 2) //nolint:gosec // len/2 fits uint32
	fresh := existing == nil

	fail := func(err error) (*stencilCoverBuffers, error) {
		if fresh {
			b.destroy()
		}
		return nil, err
	}

	if err := sr.ensureVertexBuffer(&b.fanVertBuf, "stencil_fan_verts", float32SliceToBytes(fanVerts)); err != nil {
		return fail(err)
	}
	if err := sr.ensureVertexBuffer(&b.coverVertBuf, "stencil_cover_verts", float32SliceToBytes(coverQuad[:])); err != nil {
		return fail(err)
	}
	if err := sr.ensureUniform(&b.stencilUniBuf, &b.stencilBindGroup, b, "stencil_fill", makeStencilFillUniform(w, h), stencilFillUniformSize); err != nil {
		return fail(err)
	}
	if err := sr.ensureUniform(&b.coverUniBuf, &b.coverBindGroup, b, "cover", makeCoverUniform(w, h, color), coverUniformSize); err != nil {
		return fail(err)
	}
	b.uniformLayout = sr.uniformLayout
	return b, nil
}

// ensureVertexBuffer uploads data into slot, allocating or doubling when the
// current buffer is absent or too small.
func (sr *StencilRenderer) ensureVertexBuffer(slot **wgpu.Buffer, label string, data []byte) error {
	need := uint64(len(data))
	if *slot == nil || (*slot).Size() < need {
		if *slot != nil {
			(*slot).Release()
			*slot = nil
		}
		alloc := need * 2
		if alloc == 0 {
			alloc = 4
		}
		buf, err := sr.device.CreateBuffer(&wgpu.BufferDescriptor{
			Label: label, Size: alloc,
			Usage: gputypes.BufferUsageVertex | gputypes.BufferUsageCopyDst,
		})
		if err != nil {
			return fmt.Errorf("create %s buffer: %w", label, err)
		}
		*slot = buf
	}
	if need == 0 {
		return nil
	}
	if err := sr.queue.WriteBuffer(*slot, 0, data); err != nil {
		return fmt.Errorf("write %s buffer: %w", label, err)
	}
	return nil
}

// ensureUniform rewrites a fixed-size uniform. The bind group is created once
// for the current uniform layout and kept while that layout is current.
func (sr *StencilRenderer) ensureUniform(
	buf **wgpu.Buffer, bg **wgpu.BindGroup, owner *stencilCoverBuffers,
	label string, data []byte, size uint64,
) error {
	if *buf != nil && owner.uniformLayout != sr.uniformLayout && *bg != nil {
		(*bg).Release()
		*bg = nil
	}
	if *buf == nil {
		created, group, err := sr.createUniformAndBindGroup(label, data, size)
		if err != nil {
			return err
		}
		*buf = created
		*bg = group
		return nil
	}
	if err := sr.queue.WriteBuffer(*buf, 0, data); err != nil {
		return fmt.Errorf("write %s uniform: %w", label, err)
	}
	if *bg == nil {
		group, err := sr.device.CreateBindGroup(&wgpu.BindGroupDescriptor{
			Label: label + "_bind", Layout: sr.uniformLayout,
			Entries: []wgpu.BindGroupEntry{
				{Binding: 0, Buffer: *buf, Offset: 0, Size: size},
			},
		})
		if err != nil {
			return fmt.Errorf("create %s bind group: %w", label, err)
		}
		*bg = group
	}
	return nil
}

// createUniformAndBindGroup creates a uniform buffer, uploads data, and creates
// a bind group with a single buffer binding at group(0) binding(0).
func (sr *StencilRenderer) createUniformAndBindGroup(
	label string, data []byte, size uint64,
) (*wgpu.Buffer, *wgpu.BindGroup, error) {
	buf, err := sr.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: label + "_uniform", Size: size,
		Usage: gputypes.BufferUsageUniform | gputypes.BufferUsageCopyDst,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create %s uniform: %w", label, err)
	}
	if err := sr.queue.WriteBuffer(buf, 0, data); err != nil {
		buf.Release()
		return nil, nil, fmt.Errorf("write %s uniform: %w", label, err)
	}

	bg, err := sr.device.CreateBindGroup(&wgpu.BindGroupDescriptor{
		Label: label + "_bind", Layout: sr.uniformLayout,
		Entries: []wgpu.BindGroupEntry{
			{Binding: 0, Buffer: buf, Offset: 0, Size: size},
		},
	})
	if err != nil {
		buf.Release()
		return nil, nil, fmt.Errorf("create %s bind group: %w", label, err)
	}
	return buf, bg, nil
}

// encodeAndReadback encodes the stencil-then-cover render pass, copies the
// resolve texture to a staging buffer, submits GPU commands, waits for
// completion, and writes pixel data to the target.
func (sr *StencilRenderer) encodeAndReadback(
	w, h uint32, bufs *stencilCoverBuffers, target gg.GPURenderTarget, fillRule gg.FillRule,
) error {
	encoder, err := sr.device.CreateCommandEncoder(&wgpu.CommandEncoderDescriptor{
		Label: "stencil_cover_encoder",
	})
	if err != nil {
		return fmt.Errorf("create command encoder: %w", err)
	}
	// Render pass: stencil fill + cover in a single pass.
	rp, rpErr := encoder.BeginRenderPass(sr.RenderPassDescriptor())
	if rpErr != nil {
		return fmt.Errorf("begin render pass: %w", rpErr)
	}

	// Select stencil pipeline based on fill rule.
	stencilPipeline := sr.nonZeroStencilPipeline
	if fillRule == gg.FillRuleEvenOdd {
		stencilPipeline = sr.evenOddStencilPipeline
	}

	rp.SetPipeline(stencilPipeline)
	rp.SetBindGroup(0, bufs.stencilBindGroup, nil)
	rp.SetVertexBuffer(0, bufs.fanVertBuf, 0)
	rp.Draw(gputypes.DrawArgs{VertexCount: bufs.fanVertexCount, InstanceCount: 1, FirstVertex: 0, FirstInstance: 0})

	rp.SetPipeline(sr.nonZeroCoverPipeline)
	rp.SetBindGroup(0, bufs.coverBindGroup, nil)
	// Direct renderer use has no session clip group; bind the built-in
	// no-clip group so the cover shader's @group(1) binding is satisfied.
	if sr.clipBindLayout == nil && sr.fallbackClipBG != nil {
		rp.SetBindGroup(1, sr.fallbackClipBG, nil)
	}
	rp.SetVertexBuffer(0, bufs.coverVertBuf, 0)
	rp.SetStencilReference(0)
	rp.Draw(gputypes.DrawArgs{VertexCount: 6, InstanceCount: 1, FirstVertex: 0, FirstInstance: 0})

	_ = rp.End()

	// No manual barrier before the copy: wgpu's tracker transitions the resolve texture (wgpu ≥ v0.34.6).

	// Copy resolve texture to staging buffer for CPU readback.
	rowPitch := readbackRowPitch(w)
	pixelBufSize := uint64(rowPitch) * uint64(h)
	stagingBuf, err := sr.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "stencil_staging", Size: pixelBufSize,
		Usage: gputypes.BufferUsageMapRead | gputypes.BufferUsageCopyDst,
	})
	if err != nil {
		encoder.DiscardEncoding()
		return fmt.Errorf("create staging buffer: %w", err)
	}
	defer stagingBuf.Release()

	encoder.CopyTextureToBuffer(sr.textures.resolveTex, stagingBuf, []wgpu.BufferTextureCopy{{
		BufferLayout: wgpu.ImageDataLayout{Offset: 0, BytesPerRow: rowPitch, RowsPerImage: h},
		TextureBase:  wgpu.ImageCopyTexture{Texture: sr.textures.resolveTex, MipLevel: 0},
		Size:         wgpu.Extent3D{Width: w, Height: h, DepthOrArrayLayers: 1},
	}})

	cmdBuf, err := encoder.Finish()
	if err != nil {
		return fmt.Errorf("end encoding: %w", err)
	}
	// cmdBuf freed after fence wait

	return sr.submitAndReadback(cmdBuf, stagingBuf, pixelBufSize, w, h, rowPitch, target)
}

// submitAndReadback submits the command buffer, waits for GPU completion,
// reads back pixel data, and converts BGRA to RGBA into the target buffer.
func (sr *StencilRenderer) submitAndReadback(
	cmdBuf *wgpu.CommandBuffer, stagingBuf *wgpu.Buffer,
	pixelBufSize uint64, w, h, rowPitch uint32, target gg.GPURenderTarget,
) error {
	if _, err := sr.queue.Submit(cmdBuf); err != nil {
		return fmt.Errorf("submit: %w", err)
	}

	if err := stagingBuf.Map(context.Background(), wgpu.MapModeRead, 0, pixelBufSize); err != nil {
		return fmt.Errorf("map staging: %w", err)
	}
	rng, err := stagingBuf.MappedRange(0, pixelBufSize)
	if err != nil {
		if err := stagingBuf.Unmap(); err != nil {
			slogger().Warn("unmap failed", "err", err)
		}
		return fmt.Errorf("mapped range: %w", err)
	}
	readback := make([]byte, pixelBufSize)
	copy(readback, rng.Bytes())
	if err := stagingBuf.Unmap(); err != nil {
		slogger().Warn("unmap failed", "err", err)
	}

	compositeBGRAOverRGBA(unpadRows(readback, w, h, rowPitch), target.Data, target.Width*target.Height)
	return nil
}

// RecordPath records a stencil-then-cover path into an existing render pass.
// The render pass is owned by GPURenderSession. This method performs two
// pipeline switches within the pass:
//
//  1. SetPipeline(stencilFillPipeline) + Draw(fanVertices)
//  2. SetPipeline(coverPipeline) + Draw(6)
//
// The bufs parameter holds pre-built vertex buffers, uniform buffers, and
// bind groups for the current path. The fill rule selects between non-zero
// and even-odd stencil pipelines.
//
// When depthClipped is true (GPU-CLIP-003a), depth-clipped pipeline variants
// are used. These add DepthCompare=GreaterEqual to restrict both stencil
// fill and cover passes to pixels where the clip geometry wrote depth=0.0.
func (sr *StencilRenderer) RecordPath(rp *wgpu.RenderPassEncoder, bufs *stencilCoverBuffers, fillRule gg.FillRule, clipBG *wgpu.BindGroup, depthClipped ...bool) {
	useDepthClip := len(depthClipped) > 0 && depthClipped[0]

	// Select stencil pipeline based on fill rule and depth clip state.
	var stencilPipeline *wgpu.RenderPipeline
	var coverPipeline *wgpu.RenderPipeline

	if useDepthClip && sr.pipelineWithDepthClipNZ != nil {
		// Depth-clipped variants: DepthCompare=GreaterEqual restricts to clip region.
		stencilPipeline = sr.pipelineWithDepthClipNZ
		if fillRule == gg.FillRuleEvenOdd {
			stencilPipeline = sr.pipelineWithDepthClipEO
		}
		coverPipeline = sr.pipelineWithDepthClipCover
	} else {
		// Normal path: DepthCompare=Always (no depth restriction).
		stencilPipeline = sr.nonZeroStencilPipeline
		if fillRule == gg.FillRuleEvenOdd {
			stencilPipeline = sr.evenOddStencilPipeline
		}
		coverPipeline = sr.nonZeroCoverPipeline
	}

	// Pass 1: Stencil fill (clip not needed — only writes stencil buffer).
	rp.SetPipeline(stencilPipeline)
	rp.SetBindGroup(0, bufs.stencilBindGroup, nil)
	rp.SetVertexBuffer(0, bufs.fanVertBuf, 0)
	rp.Draw(gputypes.DrawArgs{VertexCount: bufs.fanVertexCount, InstanceCount: 1, FirstVertex: 0, FirstInstance: 0})

	// Pass 2: Cover (clip applied here — writes color output).
	rp.SetPipeline(coverPipeline)
	rp.SetBindGroup(0, bufs.coverBindGroup, nil)
	if clipBG != nil {
		rp.SetBindGroup(1, clipBG, nil)
	} else if sr.clipBindLayout == nil && sr.fallbackClipBG != nil {
		// No session layout was attached: the pipelines use the built-in
		// no-clip @group(1) group, and the binding must be satisfied.
		rp.SetBindGroup(1, sr.fallbackClipBG, nil)
	}
	rp.SetVertexBuffer(0, bufs.coverVertBuf, 0)
	rp.SetStencilReference(0)
	rp.Draw(gputypes.DrawArgs{VertexCount: 6, InstanceCount: 1, FirstVertex: 0, FirstInstance: 0})
}

// makeStencilFillUniform creates the 16-byte uniform buffer for the stencil fill pass.
// Layout: viewport (vec2<f32>) + padding (vec2<f32>).
func makeStencilFillUniform(w, h uint32) []byte {
	buf := make([]byte, stencilFillUniformSize)
	binary.LittleEndian.PutUint32(buf[0:4], math.Float32bits(float32(w)))
	binary.LittleEndian.PutUint32(buf[4:8], math.Float32bits(float32(h)))
	// padding bytes 8..15 are zero
	return buf
}

// makeCoverUniform creates the 32-byte uniform buffer for the cover pass.
// Layout: viewport (vec2<f32>) + padding (vec2<f32>) + color (vec4<f32>, premultiplied alpha).
func makeCoverUniform(w, h uint32, color [4]float32) []byte {
	buf := make([]byte, coverUniformSize)
	binary.LittleEndian.PutUint32(buf[0:4], math.Float32bits(float32(w)))
	binary.LittleEndian.PutUint32(buf[4:8], math.Float32bits(float32(h)))
	// padding bytes 8..15 are zero

	// The command already carries premultiplied RGB. Applying alpha here
	// again would darken every translucent stencil fill and stroke.
	for i, channel := range color {
		binary.LittleEndian.PutUint32(buf[16+i*4:20+i*4], math.Float32bits(channel))
	}
	return buf
}

// float32SliceToBytes converts a float32 slice to a byte slice without copying.
func float32SliceToBytes(s []float32) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(&s[0])), len(s)*4) //nolint:gosec // safe float32 to bytes
}

// convertBGRAToRGBA converts pixel data from BGRA (GPU texture format) to RGBA.
// Both src and dst must have at least pixelCount*4 bytes.
func convertBGRAToRGBA(src, dst []byte, pixelCount int) {
	for i := 0; i < pixelCount; i++ {
		off := i * 4
		b, g, r, a := src[off], src[off+1], src[off+2], src[off+3]
		dst[off] = r
		dst[off+1] = g
		dst[off+2] = b
		dst[off+3] = a
	}
}

// compositeBGRAOverRGBA composites GPU readback pixels (BGRA, premultiplied
// alpha) over existing pixmap content (RGBA, premultiplied alpha) using the
// Porter-Duff "over" operator: out = src + dst * (1 - src_alpha).
//
// Transparent source pixels (alpha=0) leave the destination unchanged. Fully
// opaque source pixels (alpha=255) replace the destination. Semi-transparent
// source pixels are blended correctly with existing content.
//
// This is essential when the GPU accelerator flushes multiple times per frame
// (e.g., before each CPU text draw). Without compositing, each flush would
// clear the pixmap, losing previously rendered content.
func compositeBGRAOverRGBA(src, dst []byte, pixelCount int) {
	for i := 0; i < pixelCount; i++ {
		off := i * 4
		sa := src[off+3]
		if sa == 0 {
			continue // transparent source: leave dst unchanged
		}
		sr, sg, sb := src[off+2], src[off+1], src[off]
		if sa == 255 {
			// Fully opaque: direct copy (BGRA→RGBA swap).
			dst[off] = sr
			dst[off+1] = sg
			dst[off+2] = sb
			dst[off+3] = 255
			continue
		}
		// Semi-transparent: premultiplied "over" compositing.
		// out_c = src_c + dst_c * (255 - src_a) / 255
		// Max value: 255 + 255*255/255 = 510, but premultiplied invariant
		// guarantees src_c <= src_a, so result fits in uint8.
		invA := uint16(255 - sa)
		dst[off] = sr + uint8(uint16(dst[off])*invA/255)     //nolint:gosec // G115: premultiplied alpha guarantees no overflow
		dst[off+1] = sg + uint8(uint16(dst[off+1])*invA/255) //nolint:gosec // G115: premultiplied alpha guarantees no overflow
		dst[off+2] = sb + uint8(uint16(dst[off+2])*invA/255) //nolint:gosec // G115: premultiplied alpha guarantees no overflow
		dst[off+3] = sa + uint8(uint16(dst[off+3])*invA/255) //nolint:gosec // G115: premultiplied alpha guarantees no overflow
	}
}
