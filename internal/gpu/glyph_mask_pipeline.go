//go:build !nogpu

package gpu

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/gogpu/gg"
	"github.com/gogpu/gputypes"
	"github.com/gogpu/wgpu"
)

// Embedded glyph mask shader sources.
//
//go:embed shaders/glyph_mask.wgsl
var glyphMaskShaderSource string

//go:embed shaders/glyph_mask_lcd.wgsl
var glyphMaskLCDShaderSource string

// glyphMaskVertexStride is the byte stride per vertex in the glyph mask pipeline.
// Layout per vertex (matches MSDF text pipeline for Intel Vulkan driver compat):
//
//	position  (vec2<f32>) =  8 bytes  (location 0)
//	tex_coord (vec2<f32>) =  8 bytes  (location 1)
//
// Total = 16 bytes per vertex.
// Color is passed via per-batch uniform buffer (not per-vertex).
const glyphMaskVertexStride = 16

// glyphMaskUniformSize is the byte size of the glyph mask uniform buffer.
// Layout (grayscale):
//
//	transform (mat4x4<f32>) = 64 bytes
//	color     (vec4<f32>)   = 16 bytes
//
// Total = 80 bytes.
const glyphMaskUniformSize = 80

// glyphMaskLCDUniformSize is the byte size of the LCD uniform buffer.
// Layout:
//
//	transform  (mat4x4<f32>) = 64 bytes
//	color      (vec4<f32>)   = 16 bytes
//	atlas_size (vec2<f32>)   =  8 bytes
//	_pad       (vec2<f32>)   =  8 bytes
//
// Total = 96 bytes.
const glyphMaskLCDUniformSize = 96

// GlyphMaskPipeline manages GPU resources for alpha mask text rendering
// (Tier 6). Each text run is rendered as a set of textured quads using
// indexed drawing. The fragment shader samples a single-channel (R8) alpha
// atlas and multiplies by the text color for premultiplied output.
//
// The pipeline uses the same MSAA+depth/stencil texture pattern as
// MSDFTextPipeline for unified render pass integration. A pipelineWithStencil
// variant is provided when the render pass includes a depth/stencil
// attachment (stencil test is Always/Keep -- text does not interact with stencil).
//
// Architecture:
//
//	GPURenderSession owns persistent buffers (vertex, index, uniform)
//	GlyphMaskPipeline owns shader, layout, pipeline, sampler
//	bind groups are created per atlas texture (uniform + texture + sampler)
type GlyphMaskPipeline struct {
	device      *wgpu.Device
	queue       *wgpu.Queue
	sampleCount uint32 // MSAA sample count (4 or 1), from GPUShared

	// GPU objects for the render pipeline.
	shader        *wgpu.ShaderModule
	uniformLayout *wgpu.BindGroupLayout
	pipeLayout    *wgpu.PipelineLayout
	pipeline      *wgpu.RenderPipeline

	// Session-compatible pipeline variant with depth/stencil state.
	// Used when text participates in a unified render pass that includes
	// a stencil attachment (for stencil-then-cover paths).
	// Stencil test is Always/Keep (text does not interact with stencil).
	pipelineWithStencil *wgpu.RenderPipeline

	// Depth-clipped pipeline variant (GPU-CLIP-003a). Same as pipelineWithStencil
	// but with DepthCompare=GreaterEqual to test against the depth clip buffer.
	// Created on demand when a ScissorGroup has ClipPath set.
	pipelineWithDepthClip *wgpu.RenderPipeline

	// Default sampler for R8 atlas textures (linear filtering for smooth
	// alpha interpolation at subpixel positions).
	sampler *wgpu.Sampler

	// Dormant LCD pipeline: retained for deferred ABI compatibility, but routing
	// stays disabled until exact per-channel destination blending is available.
	// Uses a different uniform struct (96 bytes with atlas_size) and shader.
	// This avoids the Intel Vulkan null pipeline handle bug caused by
	// adding is_lcd to the grayscale uniform struct.
	lcdShader              *wgpu.ShaderModule
	lcdUniformLayout       *wgpu.BindGroupLayout
	lcdPipeLayout          *wgpu.PipelineLayout
	lcdPipelineWithStencil *wgpu.RenderPipeline

	// clipBindLayout is the shared @group(1) bind group layout for RRect clip.
	// Set by the session before ensurePipelineWithStencil.
	clipBindLayout *wgpu.BindGroupLayout
	// pipeLayoutHasClip tracks whether the current pipeLayout was created
	// with clipBindLayout included. If clipBindLayout is set after the
	// layout was created, the pipeline must be recreated.
	pipeLayoutHasClip bool
	// lcdPipeLayoutHasClip tracks the same for the LCD pipeline layout.
	lcdPipeLayoutHasClip bool
}

// NewGlyphMaskPipeline creates a new glyph mask pipeline with the given device
// and queue. The render pipeline and GPU objects are not created until
// ensurePipelineWithStencil is called.
func NewGlyphMaskPipeline(device *wgpu.Device, queue *wgpu.Queue, sampleCount uint32) *GlyphMaskPipeline {
	return &GlyphMaskPipeline{
		device:      device,
		queue:       queue,
		sampleCount: sampleCount,
	}
}

// SetClipBindLayout sets the bind group layout for the @group(1) RRect clip
// uniform. Must be called before ensurePipelineWithStencil. The layout is
// owned by the session and must not be destroyed by the pipeline.
func (p *GlyphMaskPipeline) SetClipBindLayout(layout *wgpu.BindGroupLayout) {
	p.clipBindLayout = layout
}

// Destroy releases all GPU resources held by the pipeline. Safe to call
// multiple times or on a pipeline with no allocated resources.
func (p *GlyphMaskPipeline) Destroy() {
	p.destroyLCDPipeline()
	p.destroyPipeline()
	if p.sampler != nil {
		p.sampler.Release()
		p.sampler = nil
	}
}

// ensureSharedResources compiles the shader and creates the bind group layout,
// pipeline layout, and sampler. These are shared between the base and stencil
// pipeline variants. Separated from pipeline creation to allow the stencil
// variant to be created even if the base (non-stencil) pipeline fails on
// some Intel drivers.
func (p *GlyphMaskPipeline) ensureSharedResources() error {
	if p.shader != nil && p.uniformLayout != nil && p.pipeLayout != nil && p.sampler != nil {
		return nil
	}

	if glyphMaskShaderSource == "" {
		return fmt.Errorf("glyph_mask shader source is empty")
	}

	shader, err := p.device.CreateShaderModule(&wgpu.ShaderModuleDescriptor{
		Label: "glyph_mask_shader",
		WGSL:  glyphMaskShaderSource,
	})
	if err != nil {
		return fmt.Errorf("compile glyph_mask shader: %w", err)
	}
	p.shader = shader

	// Bind group layout:
	//   Binding 0: GlyphMaskUniforms (uniform buffer, vertex+fragment)
	//   Binding 1: R8 atlas texture (texture_2d, fragment)
	//   Binding 2: Sampler (fragment)
	uniformLayout, err := p.device.CreateBindGroupLayout(&wgpu.BindGroupLayoutDescriptor{
		Label: "glyph_mask_uniform_layout",
		Entries: []gputypes.BindGroupLayoutEntry{
			{
				Binding:    0,
				Visibility: gputypes.ShaderStageVertex | gputypes.ShaderStageFragment,
				Buffer:     &gputypes.BufferBindingLayout{Type: gputypes.BufferBindingTypeUniform, MinBindingSize: glyphMaskUniformSize},
			},
			{
				Binding:    1,
				Visibility: gputypes.ShaderStageFragment,
				Texture: &gputypes.TextureBindingLayout{
					SampleType:    gputypes.TextureSampleTypeFloat,
					ViewDimension: gputypes.TextureViewDimension2D,
				},
			},
			{
				Binding:    2,
				Visibility: gputypes.ShaderStageFragment,
				Sampler:    &gputypes.SamplerBindingLayout{Type: gputypes.SamplerBindingTypeFiltering},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("create glyph_mask uniform layout: %w", err)
	}
	p.uniformLayout = uniformLayout

	glyphBGLayouts := []*wgpu.BindGroupLayout{p.uniformLayout}
	hasClip := p.clipBindLayout != nil
	if hasClip {
		glyphBGLayouts = append(glyphBGLayouts, p.clipBindLayout)
	}
	pipeLayout, err := p.device.CreatePipelineLayout(&wgpu.PipelineLayoutDescriptor{
		Label:            "glyph_mask_pipe_layout",
		BindGroupLayouts: glyphBGLayouts,
	})
	if err != nil {
		return fmt.Errorf("create glyph_mask pipeline layout: %w", err)
	}
	p.pipeLayout = pipeLayout
	p.pipeLayoutHasClip = hasClip

	// Create sampler for R8 atlas textures.
	// Nearest filtering: glyph masks are CPU-rasterized at exact device pixel size
	// with subpixel hinting. Linear filtering would blur the already-hinted bitmaps.
	// The sampler does not depend on the clip layout: a recreate after the clip
	// layout arrives keeps it instead of leaking it (P2-GPU-039).
	if p.sampler == nil {
		sampler, err := p.device.CreateSampler(&wgpu.SamplerDescriptor{
			Label:        "glyph_mask_sampler",
			AddressModeU: gputypes.AddressModeClampToEdge,
			AddressModeV: gputypes.AddressModeClampToEdge,
			AddressModeW: gputypes.AddressModeClampToEdge,
			MagFilter:    gputypes.FilterModeNearest,
			MinFilter:    gputypes.FilterModeNearest,
			MipmapFilter: gputypes.FilterModeNearest,
		})
		if err != nil {
			return fmt.Errorf("create glyph_mask sampler: %w", err)
		}
		p.sampler = sampler
	}

	return nil
}

// ensurePipelineWithStencil creates the session-compatible pipeline variant
// that includes a depth/stencil state. This pipeline is used when text is
// rendered in a unified render pass alongside stencil-then-cover paths.
// The stencil test is Always/Keep (text does not interact with stencil).
//
// The base pipeline (shader, layout, sampler) is created first if it
// doesn't exist.
func (p *GlyphMaskPipeline) ensurePipelineWithStencil() error {
	// Ensure shared resources exist (shader, layouts, sampler).
	if err := p.ensureSharedResources(); err != nil {
		return err
	}
	// If the pipeline layout was created without clip but clip is now set,
	// destroy and recreate so the layout includes @group(1). Without this,
	// SetBindGroup(1, clipBG) crashes on AMD/NVIDIA (Intel tolerates it).
	if p.clipBindLayout != nil && !p.pipeLayoutHasClip {
		p.destroyPipeline()
		if err := p.ensureSharedResources(); err != nil {
			return err
		}
	}
	if p.pipelineWithStencil != nil {
		return nil
	}

	premulBlend := gputypes.BlendStatePremultiplied()
	pipeline, err := p.device.CreateRenderPipeline(&wgpu.RenderPipelineDescriptor{
		Label:  "glyph_mask_pipeline_with_stencil",
		Layout: p.pipeLayout,
		Vertex: wgpu.VertexState{
			Module:     p.shader,
			EntryPoint: shaderEntryVS,
			Buffers:    glyphMaskVertexLayout(),
		},
		Fragment: &wgpu.FragmentState{
			Module:     p.shader,
			EntryPoint: shaderEntryFS,
			Targets: []gputypes.ColorTargetState{
				{
					Format:    gputypes.TextureFormatBGRA8Unorm,
					Blend:     &premulBlend,
					WriteMask: gputypes.ColorWriteMaskAll,
				},
			},
		},
		DepthStencil: stencilPassthroughDepthStencil(),
		Primitive:    triangleListPrimitive(),
		Multisample:  multisampleState(p.sampleCount),
	})
	if err != nil {
		return fmt.Errorf("create glyph mask pipeline with stencil: %w", err)
	}
	p.pipelineWithStencil = pipeline
	return nil
}

// ensureDepthClipPipeline creates the depth-clipped pipeline variant if needed.
// This variant uses DepthCompare=GreaterEqual for depth-based arbitrary path
// clipping (GPU-CLIP-003a).
func (p *GlyphMaskPipeline) ensureDepthClipPipeline() error {
	if p.pipelineWithDepthClip != nil {
		return nil
	}
	if err := p.ensurePipelineWithStencil(); err != nil {
		return err
	}

	premulBlend := gputypes.BlendStatePremultiplied()
	pipeline, err := p.device.CreateRenderPipeline(&wgpu.RenderPipelineDescriptor{
		Label:  "glyph_mask_pipeline_depth_clip",
		Layout: p.pipeLayout,
		Vertex: wgpu.VertexState{
			Module:     p.shader,
			EntryPoint: shaderEntryVS,
			Buffers:    glyphMaskVertexLayout(),
		},
		Fragment: &wgpu.FragmentState{
			Module:     p.shader,
			EntryPoint: shaderEntryFS,
			Targets: []gputypes.ColorTargetState{
				{
					Format:    gputypes.TextureFormatBGRA8Unorm,
					Blend:     &premulBlend,
					WriteMask: gputypes.ColorWriteMaskAll,
				},
			},
		},
		DepthStencil: depthClipDepthStencil(),
		Primitive:    triangleListPrimitive(),
		Multisample:  multisampleState(p.sampleCount),
	})
	if err != nil {
		return fmt.Errorf("create glyph mask pipeline with depth clip: %w", err)
	}
	p.pipelineWithDepthClip = pipeline
	return nil
}

// RecordDraws records glyph mask draw commands into an existing render pass.
// The render pass is owned by GPURenderSession. This method uses the
// pipelineWithStencil variant because the session's render pass includes
// a depth/stencil attachment.
//
// When depthClipped is true (GPU-CLIP-003a), the depth-clipped pipeline
// variant is used to test fragments against the depth clip buffer.
//
// The resources parameter holds pre-built vertex/index buffers, uniform buffer,
// and bind group for the current frame. If isLCD is true and the LCD pipeline
// is available, the LCD pipeline is used for per-channel alpha compositing.
func (p *GlyphMaskPipeline) RecordDraws(rp *wgpu.RenderPassEncoder, resources *glyphMaskFrameResources, clipBG *wgpu.BindGroup, depthClipped ...bool) {
	if resources == nil || len(resources.drawCalls) == 0 {
		return
	}

	depthClipRequested := len(depthClipped) > 0 && depthClipped[0]
	useDepthClip := depthClipRequested && p.pipelineWithDepthClip != nil

	// Never reinterpret a 3x-wide LCD atlas resource as a grayscale mask. There
	// is no LCD depth-clip variant either, so that combination must also remain
	// undrawn rather than binding the incompatible grayscale pipeline.
	if resources.isLCD && (p.lcdPipelineWithStencil == nil || depthClipRequested) {
		return
	}

	// Select the pipeline only after validating that the resource format has an
	// exact matching pipeline.
	selectedPipeline := p.pipelineWithStencil
	switch {
	case resources.isLCD:
		selectedPipeline = p.lcdPipelineWithStencil
	case useDepthClip:
		selectedPipeline = p.pipelineWithDepthClip
	}

	rp.SetPipeline(selectedPipeline)
	if clipBG != nil {
		rp.SetBindGroup(1, clipBG, nil)
	}
	rp.SetVertexBuffer(0, resources.vertBuf, 0)
	rp.SetIndexBuffer(resources.idxBuf, gputypes.IndexFormatUint16, 0)
	for _, dc := range resources.drawCalls {
		if dc.indexCount == 0 {
			continue
		}
		rp.SetBindGroup(0, dc.bindGroup, nil)
		rp.DrawIndexed(gputypes.DrawIndexedArgs{IndexCount: dc.indexCount, InstanceCount: 1, FirstIndex: dc.indexOffset, BaseVertex: 0, FirstInstance: 0})
	}
}

// ensureLCDPipelineWithStencil creates the dormant LCD pipeline variant. It is
// retained for ABI compatibility but must not be routed to until the backend
// has exact per-channel destination blending. It uses a separate shader
// (glyph_mask_lcd.wgsl) with a 96-byte uniform including atlas_size.
//
// This is a separate pipeline from the grayscale one (Skia pattern) to avoid
// the Intel Vulkan null pipeline handle bug that occurs when adding fields to
// the grayscale uniform struct.
func (p *GlyphMaskPipeline) ensureLCDPipelineWithStencil() error {
	// Ensure base resources exist (sampler is shared).
	if err := p.ensureSharedResources(); err != nil {
		return err
	}

	// If the LCD pipeline layout was created without clip but clip is now set,
	// destroy and recreate.
	if p.clipBindLayout != nil && !p.lcdPipeLayoutHasClip {
		p.destroyLCDPipeline()
	}
	if p.lcdPipelineWithStencil != nil {
		return nil
	}

	if glyphMaskLCDShaderSource == "" {
		return fmt.Errorf("glyph_mask_lcd shader source is empty")
	}

	lcdShader, err := p.device.CreateShaderModule(&wgpu.ShaderModuleDescriptor{
		Label: "glyph_mask_lcd_shader",
		WGSL:  glyphMaskLCDShaderSource,
	})
	if err != nil {
		return fmt.Errorf("compile glyph_mask_lcd shader: %w", err)
	}
	p.lcdShader = lcdShader

	// LCD bind group layout: same bindings as grayscale (uniform, texture, sampler)
	// but with a larger uniform buffer (96 bytes instead of 80).
	lcdUniformLayout, err := p.device.CreateBindGroupLayout(&wgpu.BindGroupLayoutDescriptor{
		Label: "glyph_mask_lcd_uniform_layout",
		Entries: []gputypes.BindGroupLayoutEntry{
			{
				Binding:    0,
				Visibility: gputypes.ShaderStageVertex | gputypes.ShaderStageFragment,
				Buffer:     &gputypes.BufferBindingLayout{Type: gputypes.BufferBindingTypeUniform, MinBindingSize: glyphMaskUniformSize},
			},
			{
				Binding:    1,
				Visibility: gputypes.ShaderStageFragment,
				Texture: &gputypes.TextureBindingLayout{
					SampleType:    gputypes.TextureSampleTypeFloat,
					ViewDimension: gputypes.TextureViewDimension2D,
				},
			},
			{
				Binding:    2,
				Visibility: gputypes.ShaderStageFragment,
				Sampler:    &gputypes.SamplerBindingLayout{Type: gputypes.SamplerBindingTypeFiltering},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("create glyph_mask_lcd uniform layout: %w", err)
	}
	p.lcdUniformLayout = lcdUniformLayout

	lcdBGLayouts := []*wgpu.BindGroupLayout{p.lcdUniformLayout}
	hasClip := p.clipBindLayout != nil
	if hasClip {
		lcdBGLayouts = append(lcdBGLayouts, p.clipBindLayout)
	}
	lcdPipeLayout, err := p.device.CreatePipelineLayout(&wgpu.PipelineLayoutDescriptor{
		Label:            "glyph_mask_lcd_pipe_layout",
		BindGroupLayouts: lcdBGLayouts,
	})
	if err != nil {
		return fmt.Errorf("create glyph_mask_lcd pipeline layout: %w", err)
	}
	p.lcdPipeLayout = lcdPipeLayout
	p.lcdPipeLayoutHasClip = hasClip

	premulBlend := gputypes.BlendStatePremultiplied()
	lcdPipeline, err := p.device.CreateRenderPipeline(&wgpu.RenderPipelineDescriptor{
		Label:  "glyph_mask_lcd_pipeline_with_stencil",
		Layout: p.lcdPipeLayout,
		Vertex: wgpu.VertexState{
			Module:     p.lcdShader,
			EntryPoint: shaderEntryVS,
			Buffers:    glyphMaskVertexLayout(),
		},
		Fragment: &wgpu.FragmentState{
			Module:     p.lcdShader,
			EntryPoint: shaderEntryFS,
			Targets: []gputypes.ColorTargetState{
				{
					Format:    gputypes.TextureFormatBGRA8Unorm,
					Blend:     &premulBlend,
					WriteMask: gputypes.ColorWriteMaskAll,
				},
			},
		},
		DepthStencil: stencilPassthroughDepthStencil(),
		Primitive:    triangleListPrimitive(),
		Multisample:  multisampleState(p.sampleCount),
	})
	if err != nil {
		return fmt.Errorf("create glyph mask LCD pipeline with stencil: %w", err)
	}
	p.lcdPipelineWithStencil = lcdPipeline
	return nil
}

// destroyPipeline releases all pipeline resources in reverse creation order.
func (p *GlyphMaskPipeline) destroyPipeline() {
	if p.device == nil {
		return
	}
	if p.pipelineWithDepthClip != nil {
		p.pipelineWithDepthClip.Release()
		p.pipelineWithDepthClip = nil
	}
	if p.pipelineWithStencil != nil {
		p.pipelineWithStencil.Release()
		p.pipelineWithStencil = nil
	}
	if p.pipeline != nil {
		p.pipeline.Release()
		p.pipeline = nil
	}
	if p.pipeLayout != nil {
		p.pipeLayout.Release()
		p.pipeLayout = nil
		p.pipeLayoutHasClip = false
	}
	if p.uniformLayout != nil {
		p.uniformLayout.Release()
		p.uniformLayout = nil
	}
	if p.shader != nil {
		p.shader.Release()
		p.shader = nil
	}
}

// destroyLCDPipeline releases LCD pipeline resources in reverse creation order.
func (p *GlyphMaskPipeline) destroyLCDPipeline() {
	if p.device == nil {
		return
	}
	if p.lcdPipelineWithStencil != nil {
		p.lcdPipelineWithStencil.Release()
		p.lcdPipelineWithStencil = nil
	}
	if p.lcdPipeLayout != nil {
		p.lcdPipeLayout.Release()
		p.lcdPipeLayout = nil
		p.lcdPipeLayoutHasClip = false
	}
	if p.lcdUniformLayout != nil {
		p.lcdUniformLayout.Release()
		p.lcdUniformLayout = nil
	}
	if p.lcdShader != nil {
		p.lcdShader.Release()
		p.lcdShader = nil
	}
}

// ---- Per-frame GPU resources ----

// glyphMaskDrawCall represents a single draw call within a glyph mask batch.
type glyphMaskDrawCall struct {
	indexOffset uint32 // first index in the shared index buffer
	indexCount  uint32 // number of indices for this draw
	bindGroup   *wgpu.BindGroup
}

// glyphMaskFrameResources holds per-frame GPU resources for glyph mask rendering.
type glyphMaskFrameResources struct {
	vertBuf   *wgpu.Buffer
	idxBuf    *wgpu.Buffer
	drawCalls []glyphMaskDrawCall
	isLCD     bool // true when LCD pipeline should be used
}

// ---- Vertex layout ----

// glyphMaskVertexLayout returns the vertex buffer layout for the glyph mask pipeline.
// Matches VertexInput in glyph_mask.wgsl:
//
//	location 0: position  (vec2<f32>)
//	location 1: tex_coord (vec2<f32>)
//
// Color and is_lcd are in the uniform buffer (per-batch, not per-vertex).
// This matches the MSDF text pipeline layout and avoids Intel Vulkan driver
// issues with >2 vertex attributes.
func glyphMaskVertexLayout() []gputypes.VertexBufferLayout {
	return []gputypes.VertexBufferLayout{
		{
			ArrayStride: glyphMaskVertexStride,
			StepMode:    gputypes.VertexStepModeVertex,
			Attributes: []gputypes.VertexAttribute{
				{Format: gputypes.VertexFormatFloat32x2, Offset: 0, ShaderLocation: 0}, // position
				{Format: gputypes.VertexFormatFloat32x2, Offset: 8, ShaderLocation: 1}, // tex_coord
			},
		},
	}
}

// ---- Data types for GlyphMaskPipeline ----

// GlyphMaskQuad represents a single glyph quad for alpha mask rendering.
// Each glyph is rendered as a textured quad with position and UV.
type GlyphMaskQuad struct {
	// Position of quad corners in screen/local space.
	X0, Y0, X1, Y1 float32

	// UV coordinates in R8 atlas [0, 1].
	// For LCD glyphs, UVs span the 3x-wide region in the atlas.
	U0, V0, U1, V1 float32
}

type glyphPageChange struct {
	quadIndex int
	page      int
}

// GlyphMaskBatch represents a batch of glyph mask quads with shared
// rendering parameters. Multiple batches may use different atlas pages,
// transforms, or colors.
type GlyphMaskBatch struct {
	// Quads is the list of glyph quads to render.
	Quads []GlyphMaskQuad

	// Transform is the 2D affine transform for this batch.
	Transform gg.Matrix

	// Color is the text color (RGBA, premultiplied alpha) for this batch.
	// All glyphs in a batch share the same color (set per DrawString call).
	Color [4]float32

	// IsLCD indicates this batch contains deferred LCD subpixel resources.
	// Current engines downgrade before rasterization, so normal output is false.
	// The atlas region contains 3 R8 texels per logical pixel (R, G, B coverage).
	IsLCD bool

	// AtlasWidth and AtlasHeight are the dimensions of the R8 atlas texture
	// in texels. Used by the LCD fragment shader to compute the texel step
	// for sampling adjacent R, G, B coverage texels.
	AtlasWidth  float32
	AtlasHeight float32

	// AtlasPageIndex identifies which atlas page (R8 texture) to use.
	AtlasPageIndex int
	pageChanges    []glyphPageChange
}

// CanMerge reports whether other can be merged into this batch.
// Batches are mergeable when they share the same visual properties
// (transform, color, LCD mode, atlas page) — only the quad list differs.
// This enables draw call coalescing: multiple DrawString calls with the
// same style produce a single GPU draw call (ADR-031).
func (b *GlyphMaskBatch) CanMerge(other GlyphMaskBatch) bool {
	return b.Transform == other.Transform &&
		b.Color == other.Color &&
		b.IsLCD == other.IsLCD &&
		b.AtlasPageIndex == other.AtlasPageIndex
}

// ---- Vertex/index/uniform data builders ----

// buildGlyphMaskVertexData serializes GlyphMaskQuad slices into raw vertex
// bytes suitable for GPU upload. Each quad produces 4 vertices x 16 bytes = 64 bytes.
func buildGlyphMaskVertexData(quads []GlyphMaskQuad) []byte {
	if len(quads) == 0 {
		return nil
	}
	data := make([]byte, len(quads)*4*glyphMaskVertexStride)
	off := 0
	for _, q := range quads {
		// Vertex 0: top-left
		writeGlyphMaskVertex(data[off:], q.X0, q.Y0, q.U0, q.V0)
		off += glyphMaskVertexStride
		// Vertex 1: top-right
		writeGlyphMaskVertex(data[off:], q.X1, q.Y0, q.U1, q.V0)
		off += glyphMaskVertexStride
		// Vertex 2: bottom-right
		writeGlyphMaskVertex(data[off:], q.X1, q.Y1, q.U1, q.V1)
		off += glyphMaskVertexStride
		// Vertex 3: bottom-left
		writeGlyphMaskVertex(data[off:], q.X0, q.Y1, q.U0, q.V1)
		off += glyphMaskVertexStride
	}
	return data
}

// writeGlyphMaskVertex writes a single glyph mask vertex into buf.
// Only position and texcoord are per-vertex; color/isLCD are per-batch uniform.
func writeGlyphMaskVertex(buf []byte, x, y, u, v float32) {
	binary.LittleEndian.PutUint32(buf[0:4], math.Float32bits(x))
	binary.LittleEndian.PutUint32(buf[4:8], math.Float32bits(y))
	binary.LittleEndian.PutUint32(buf[8:12], math.Float32bits(u))
	binary.LittleEndian.PutUint32(buf[12:16], math.Float32bits(v))
}

// buildGlyphMaskIndexData serializes quad indices into raw bytes for GPU upload.
// Uses the same index pattern as MSDF text: 0,1,2, 2,3,0 per quad.
func buildGlyphMaskIndexData(numQuads int) []byte {
	indices := generateQuadIndices(numQuads) // reuse from text_pipeline.go
	data := make([]byte, len(indices)*2)
	for i, idx := range indices {
		binary.LittleEndian.PutUint16(data[i*2:], idx)
	}
	return data
}

// makeGlyphMaskUniform creates the 80-byte uniform buffer for a glyph mask batch.
// The uniform contains the transform matrix and text color.
func makeGlyphMaskUniform(transform gg.Matrix, color [4]float32) []byte {
	buf := make([]byte, glyphMaskUniformSize)
	off := 0

	// Transform: WGSL mat4x4<f32> is stored COLUMN-MAJOR in memory.
	// Column-major storage for WGSL:
	//   col0=[A,D,0,0]  col1=[B,E,0,0]  col2=[0,0,1,0]  col3=[C,F,0,1]
	t := [16]float32{
		float32(transform.A), float32(transform.D), 0, 0, // column 0
		float32(transform.B), float32(transform.E), 0, 0, // column 1
		0, 0, 1, 0, // column 2
		float32(transform.C), float32(transform.F), 0, 1, // column 3
	}
	for _, v := range t {
		binary.LittleEndian.PutUint32(buf[off:], math.Float32bits(v))
		off += 4
	}

	// Color (vec4<f32>): premultiplied RGBA.
	for i := range 4 {
		binary.LittleEndian.PutUint32(buf[off:], math.Float32bits(color[i]))
		off += 4
	}

	return buf
}

// makeGlyphMaskLCDUniform creates the 96-byte uniform buffer for an LCD batch.
// The uniform contains the transform matrix, text color, and atlas dimensions
// (needed by the LCD fragment shader to compute the texel step for sampling
// adjacent R, G, B coverage texels).
func makeGlyphMaskLCDUniform(transform gg.Matrix, color [4]float32, atlasW, atlasH float32) []byte {
	buf := make([]byte, glyphMaskLCDUniformSize)
	off := 0

	// Transform (mat4x4<f32>, column-major).
	t := [16]float32{
		float32(transform.A), float32(transform.D), 0, 0,
		float32(transform.B), float32(transform.E), 0, 0,
		0, 0, 1, 0,
		float32(transform.C), float32(transform.F), 0, 1,
	}
	for _, v := range t {
		binary.LittleEndian.PutUint32(buf[off:], math.Float32bits(v))
		off += 4
	}

	// Color (vec4<f32>): premultiplied RGBA.
	for i := range 4 {
		binary.LittleEndian.PutUint32(buf[off:], math.Float32bits(color[i]))
		off += 4
	}

	// Atlas size (vec2<f32>): width and height of the R8 atlas texture.
	binary.LittleEndian.PutUint32(buf[off:], math.Float32bits(atlasW))
	off += 4
	binary.LittleEndian.PutUint32(buf[off:], math.Float32bits(atlasH))
	off += 4

	// Padding (vec2<f32>): align to 16-byte boundary.
	binary.LittleEndian.PutUint32(buf[off:], 0)
	off += 4
	binary.LittleEndian.PutUint32(buf[off:], 0)

	return buf
}
