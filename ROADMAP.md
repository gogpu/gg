# gg Roadmap

> **Enterprise-Grade 2D Graphics Library for Go**
>
> Designed to power IDEs, browsers, and professional graphics applications.

---

## Vision

**gg** is a Pure Go 2D graphics library following modern Rust patterns (vello, tiny-skia, kurbo). Our goal is to provide production-ready 2D rendering for Go applications without CGO dependencies.

### Core Principles

1. **Pure Go** — No CGO, easy cross-compilation, single binary deployment
2. **GPU-First** — Designed for GPU acceleration from day one
3. **Production-Ready** — Enterprise-grade error handling and patterns
4. **API Stability** — Semantic versioning with clear deprecation policy

---

## Current State: v0.52.14

✅ **Production-ready** with GPU-accelerated rendering:
- **SparseStrips winding no longer double-counts edges left of a tile** (P2-RAST-016) — the tile fine and strip renderers drop the rolling winding delta that `CalculateBackdrop` already carries: under `FillRuleEvenOdd` a circle's rightmost tile lost its inside pixels and grew a ~2px sliver at the tangent column, under NonZero the tangent column outside the shape stayed filled, and rectangle right-edge tiles were off the same way
- **wgpu v0.35.14** — wgpu v0.35.13 → v0.35.14 (naga v0.22.11: WGSL `f64` and the `lf` suffix now require `enable wgpu_f64;`, Rust naga parity; webgpu v0.6.3; `golang.org/x/sys` v0.47.0 → v0.51.0 via MVS; goffi v0.6.10, gpucontext v0.32.3 and gputypes v0.9.3 unchanged)
- **Stray Linux demo binary untracked** — `examples/gogpu_integration/integration-demo-linux` (11.5 MB ELF) is no longer tracked and `integration-demo-*` binaries in that example are ignored
- **`ggcanvas.Canvas.Draw` starts the canvas context's GPU frame** (gogpu/wgpu#460) — `Draw` calls `Context.BeginGPUFrame` before the draw callback so the canvas context's `GPURenderSession` releases completed command buffers from the previous frame (the `Canvas.Draw` + `Canvas.Render` Go-heap retention); `GPURenderContext.BeginFrame` also releases the bind groups and depth-clip buffers deferred from shared-encoder frames (ADR-056)
- **wgpu v0.35.13** — wgpu v0.35.12 → v0.35.13 (Metal: queue order for writes into host-writable textures and fail-closed completion tracking, gogpu/wgpu#522; SPIR-V shader modules on Metal, GLES and DX12, gogpu/wgpu#523; both by @samyfodil); naga v0.22.9 → v0.22.10 (MSL fixes, gogpu/naga#290, gogpu/naga#291 and gogpu/naga#292)
- **Text layout tables prepared once per font** (#581, by @grant-pairti) — GPOS/GSUB Coverage and ClassDef are parsed when the font's layout tables load instead of on every `Shape`, so shaping text on fonts with kerning, ligatures or substitutions stops reallocating those tables (second `Shape("A")` on Noto Serif: 16 → 9 allocations); glyph-mask batches keep their atlas pages, and stencil-then-cover buffers are reused across frames
- **wgpu v0.35.12** — wgpu v0.35.11 → v0.35.12 (GLES: `CopyTextureToBuffer` writes the copied rows into the GL buffer as well as its CPU shadow, gogpu/wgpu#518; Metal: point-list pipelines draw points at one pixel, gogpu/wgpu#521; both by @samyfodil); goffi v0.6.9 → v0.6.10 and webgpu v0.6.1 → v0.6.2 indirect
- **wgpu v0.35.11** — wgpu v0.35.9 → v0.35.11 (Metal: the present command buffer is released, fixing the native `MTLCommandBuffer` leak, gogpu/wgpu#519 / #460; software backend: vertex-buffer draws run their fragment shader when the vertex shader writes no `@location` output, and missing vertex components are filled from `(0,0,0,1)`, gogpu/wgpu#517 by @samyfodil); gpucontext v0.32.2 → v0.32.3
- **Hairline stroke snapping fixed** (#578, by @dmitryzhvinklis; fixes #576) — closed contours keep their edges when snapped and a path starting with `LineTo` gets its implicit origin snapped too
- **Go 1.27 floor, wgpu v0.35.9** — `go.mod` `go 1.27.0` (the 14 examples and `tools` too); CI reads the floor from `go.mod` (`test-minimum`, `README parity`), GOTOOLCHAIN local everywhere; dependencies wgpu v0.35.9, naga v0.22.9, gputypes v0.9.3, gpucontext v0.32.2
- **Command buffers freed on submission completion** (#545, @arturonaredo) — one `pendingCmdBuf` slice pairs each buffer with its queue submission index; `Queue.Poll`-gated release, and a failed `WaitIdle` retains buffers and textures
- **Gradient fills and strokes stay on the CPU** (#539, @timzifer) — the GPU tiers no longer paint gradients as one flat colour
- **SVG arc control points fixed** (#572, @sulaimwn) — `ParseSVGPath` uses the signed quarter-angle tangent (fixes #567)
- **Software mode clears on a hardware switch** (#568, @janearc) — switching to a hardware adapter restores the GPU shape pipelines
- **CPU glyph-mask cache per font** (#543, @timzifer) — bounded LRU per font, released on `FontSource.Close`
- **Rasterizer active-edge optimizations** (#542, @timzifer) — direct alpha runs, sorted crossing checks, ordered active edge table
- **Clip coverage mask cache** (#516, @kivutar) — each non-rectangular clip-stack state builds its mask once
- **Tile coverage filler winding fix** (#571) — NonZero fills through the tile coverage fillers no longer join separate contours; rotated or sheared anti-aliased text on the CPU path renders correctly
- **wgpu v0.35.6 / ADR-070 adaptation** — the GPU path runs on the current wgpu stack (wgpu v0.35.6, naga v0.22.7, gputypes v0.9.2, gpucontext v0.32.1); about 17.7K lines of legacy wrappers around the removed `wgpu/core` are gone
- **Bounded curve subdivision** (#541) — the analytic rasterizer can no longer stack-overflow on large float32 coordinates
- **Draws never vanish without a device** (#534) — path draws report the CPU fallback instead of being silently dropped
- **Thread-safe Close and GPU context** — idempotent `Close`, one render context per `Context`
- **Font fallback on the GPU text path** (#513) — text with a mixed-font `MultiFace`/`FilteredFace` is split by source face, each glyph keeps its face, and single-font runs stay on the glyph-mask and MSDF pipelines
- **Reused ggcanvas** (#496, ADR-064) — `New`/`NewWithScale` return the existing canvas for the same device, size and scale, keyed by the provider's GPU handles
- **MSAA sample-count cap** (#547) — `SetAcceleratorMaxSampleCount(1)` turns multi-sampling off for apps that do not need it
- **Forward-diff curve edges** (ADR-063) — Skia AAA forward-diff pipeline (updateQuadratic/updateCubic) with deviation-based subdivision. Value-type curve edges (zero per-edge heap allocs).
- **SVG vector icon rendering** — RenderToScene with stroke hinting for crisp icons at any size
- **Skia cubicStroke** — direct cubic offset algorithm for higher-quality stroked curves
- **Hairline rasterizer** — Skia/tiny-skia pattern for thin strokes (device-pixel width ≤ 1.0)
- **GPU text grayscale default** (BUG-TEXT-001) — MSDF-to-mask threshold raised from 48px to 64px
- **Mask gamma correction** — Skia SkMaskGamma for consistent light-on-dark text
- **Bilinear image sampling** — scene renderer upgraded from nearest-neighbor (BUG-ICON-001)
- **Text stroke/outline** (ADR-033) — StrokeString + TextPath, Skia/Cairo/HTML5 pattern
- **Aliased text** (ADR-034) — TextModeAliased on GPU (Tier 6 NoAAFiller) AND CPU (per-glyph binary rasterization), Skia kAlias parity
- **Per-glyph text rendering** (ADR-039) — fractional glyph advances (Skia linearMetrics), hinted outlines + fractional positioning
- **Stroke inner join** (ADR-038) — tiny-skia parity, no teeth on thick strokes
- **SparseStripsFiller winding** — Vello backdrop.wgsl prefix-sum backdrop; winding from the backdrop alone (P2-RAST-016)
- **SDF thin stroke fallback** (ADR-040) — lineWidth < 2.0 → geometric expansion
- **NaN safety** (ADR-035) — depth guards on all 12 recursive flatten functions
- **CJK text rendering** (ADR-027) — script-aware hinting, exact-size rasterization, dual MSDF atlas 64/128px
- **Damage-aware compositing** (ADR-026) — LoadOpLoad + scissor, TrackDamageRect, debug overlay dedup
- **Scene text TagText** (ADR-022) — glyph references, shape-once, DrawShapedGlyphs (Skia drawTextBlob)
- **ClearType LCD auto-detection** (ADR-024) — Windows SPI, macOS None, Linux Xft/Wayland
- **Four-level damage pipeline** (ADR-021) — Object Diff → Tile Dirty → GPU Scissor → OS Present
- Seven-tier GPU render pipeline (SDF + Convex + Stencil+Cover + Textured Quad + MSDF Text + Compute + Glyph Mask)
- Zero-readback compositor pipeline (ADR-015/016), single command buffer (ADR-017)
- All 5 backends: Vulkan, DX12, DX12+DXIL, GLES, Software
- Skia AAA pixel-perfect rasterizer, Vello 9-stage compute pipeline
- Smart multi-engine rasterizer — 6 algorithms with per-path auto-selection
- SVG renderer, Recording System (PDF/SVG export), premultiplied alpha, 29 blend modes

---

## Roadmap to v1.0.0 (November 2027 — Go's 18th anniversary)

### v0.49.x — Font Stack Foundation (Q2-Q3 2026) ✅ COMPLETE
- [x] **Enterprise auto-hinter** — skrifa golden parity, 17/19 diff=0, 6 scripts
- [x] **TrueType bytecode interpreter** — 200+ opcodes, 624/624 skrifa diff=0
- [x] **HVAR variable font advance** — own parser, ItemVariationStore

### v0.50.0 — Pure Go Font Stack (Q3 2026) ✅ COMPLETE
- [x] **Own font table parsers** — cmap (format 4/6/12), hmtx/hhea, name, head/OS/2
- [x] **gvar/avar variable font outlines** — IUP interpolation, skrifa phantom diff=0
- [x] **GSUB/GPOS shaper** — ligatures, kerning, 5-10x faster than HarfBuzz
- [x] **Integration** — ownParsedFont + OwnShaper as defaults, sfnt/go-text decoupled
- [x] **Performance benchmarks** — 27 benchmarks, own parser 7-46x faster than sfnt

### v0.51.0 — Gradients & Clipping (Q3-Q4 2026)
- [ ] **Linear & radial gradients** — BrushLinearGradient/BrushRadialGradient, GPU SDF gradient shader
- [ ] **GPU-CLIP-003d** — stencil-based arbitrary path clip for text + complex shapes
- [ ] **Thread safety** (#365) — atomic global caches, Context.closed CAS, sync.Once for gpuCtx
- [ ] **Performance** (#365) — scissor groups ownership transfer (~5-10% CPU), path conversion scratch buffers

### v0.52.0 — API Quality (Q4 2026)
- [ ] **Type alias cleanup** (#365) — replace 7 public aliases with real types (breaking)
- [ ] **Error hierarchy** — GPUError, FontError, RenderError with sentinel values
- [ ] **wgpu#218 migration** — gputypes direct imports (13 files, 86 lines)
- [ ] **Deprecated Paint fields** — removal or v2.0 commitment (Pattern, LineWidth, LineCap, LineJoin)
- [ ] **Test coverage for GPU core** — gpu_render_context.go (0 tests → 50+), render_session.go expansion

### v0.53.0+ — Advanced Features (Q4 2026 – Q1 2027)
- [ ] **Conic gradients** — sweep/angular gradient (CSS conic-gradient parity)
- [ ] **Mesh gradients** — Coons patch (Inkscape/SVG2 pattern)
- [ ] **Path boolean operations** — union, intersect, difference, XOR (Skia PathOps)
- [ ] **GPU blur/shadow** — Gaussian blur compute shader, drop shadows (Skia SkMaskFilter)
- [ ] **Backdrop filters** — blur, color matrix behind layers (CSS backdrop-filter, Flutter BackdropFilter)
- [ ] **Color filter layers** — hue/saturation/brightness per-layer (Skia SkColorFilter)

### v0.54.0 — Platform Expansion (Q1–Q2 2027)
- [ ] **WebAssembly** — browser rendering via wgpu Browser backend (js,wasm build tag)
- [ ] **Android/iOS** — mobile GPU rendering via wgpu Metal/Vulkan
- [ ] **SVG 2.0 compliance** — full SVG rendering (JSVG-level feature parity)
- [ ] **PDF export improvements** — gradients, clipping, transparency in PDF output

### Pre-1.0.0 — API Freeze Blockers
- [ ] **API-001** — GPU handle API shape: generics `Handle[Tag]` vs plain structs
- [ ] **API-002** — eliminate remaining `any` (PresentTexture, DrawText face, Canvas.texture)
- [ ] **API-003** — full public API review: exported types, interfaces, error types
- [ ] **fogleman/gg migration guide** — side-by-side comparison, breaking changes documented
- [ ] **Performance baseline** — published benchmarks with regression tracking
- [ ] **90%+ test coverage** on core API (context.go, path.go, software.go)

### v1.0.0 — Production Release (November 2027)
- [ ] API stability guarantee — no breaking changes without major version bump
- [ ] Semantic versioning commitment with deprecation policy
- [ ] Enterprise deployment guide with configuration reference
- [ ] Comprehensive pkg.go.dev documentation with examples for every public type
- [ ] Long-term support plan (LTS branch for critical fixes)

---

## Current Release

### v0.52.14 — Current
- [x] **SparseStrips winding no longer double-counts edges left of a tile** (P2-RAST-016) — EvenOdd parity holes and slivers at a circle's rightmost column, the NonZero tangent column outside the shape, and rectangle right-edge tiles fixed in both the fine and strip renderers
- [x] **wgpu v0.35.14** — naga v0.22.11 (`f64`/`lf` require `enable wgpu_f64;`), webgpu v0.6.3, `golang.org/x/sys` v0.51.0 via MVS; goffi v0.6.10, gpucontext v0.32.3 and gputypes v0.9.3 unchanged
- [x] **Stray Linux demo binary removed from tracking** — `examples/gogpu_integration/integration-demo-linux` (11.5 MB) untracked, `integration-demo-*` ignored
- [x] **`examples/gogpu_integration` README requirements corrected** — the Go 1.27 line and a pointer to `go.mod` instead of stale minimums

### v0.52.13 ✅ Released
- [x] **`ggcanvas.Canvas.Draw` starts the canvas context's GPU frame** (gogpu/wgpu#460) — `Draw` calls `Context.BeginGPUFrame`; `GPURenderContext.BeginFrame` releases deferred shared-encoder resources (ADR-056)
- [x] **wgpu v0.35.13** — Metal host-writable texture write ordering + fail-closed completion (gogpu/wgpu#522); SPIR-V shader modules on Metal, GLES and DX12 (gogpu/wgpu#523), both by @samyfodil; naga v0.22.10 (gogpu/naga#290, gogpu/naga#291 and gogpu/naga#292)

### v0.52.12 ✅ Released
- [x] **Text layout tables prepared once per font** (#581, by @grant-pairti) — GPOS/GSUB Coverage and ClassDef parsed when the font's layout tables load; glyph-mask batches keep their atlas pages; stencil-then-cover buffers reused across frames
- [x] **wgpu v0.35.12** — GLES `CopyTextureToBuffer` (#518) and Metal point-list (#521), both by @samyfodil; goffi v0.6.10, webgpu v0.6.2 indirect

### v0.52.11 ✅ Released
- [x] **wgpu v0.35.11** — wgpu v0.35.9 → v0.35.11 (Metal present command-buffer release, gogpu/wgpu#519 / #460; software backend shader fixes, gogpu/wgpu#517 by @samyfodil); gpucontext v0.32.3
- [x] **Hairline stroke snapping fixed** (#578, by @dmitryzhvinklis; fixes #576) — closed contours and the implicit origin

### v0.52.10 ✅ Released
- [x] **Go 1.27 floor + wgpu v0.35.9** — `go 1.27.0` in `go.mod`, the examples and `tools`; CI reads the floor from `go.mod`; dependencies wgpu v0.35.9, naga v0.22.9, gputypes v0.9.3, gpucontext v0.32.2
- [x] **Command buffers freed on submission completion** (#545, @arturonaredo) — `pendingCmdBuf` pairs buffer and submission index; `Queue.Poll`-gated release; failed `WaitIdle` retains buffers and textures
- [x] **Gradient fills and strokes stay on the CPU** (#539, @timzifer)
- [x] **SVG arc control points fixed** (#572, @sulaimwn) — fixes #567
- [x] **Software mode clears on a hardware switch** (#568, @janearc)
- [x] **CPU glyph-mask cache per font** (#543, @timzifer)
- [x] **Rasterizer active-edge optimizations** (#542, @timzifer)
- [x] **Clip coverage mask cache** (#516, @kivutar)

### v0.52.9 ✅ Released
- [x] **Tile coverage filler winding fix** (#571) — the winding now describes each segment's original direction; NonZero no longer fills the space between contours, and rotated or sheared AA text on the CPU path renders correctly

### v0.52.8 ✅ Released
- [x] **wgpu v0.35.6 / ADR-070 adaptation** — `wgpu/core` dependency removed, ~17.7K lines of dead wrappers deleted, GPU tests on the `wgputest` seam
- [x] **Bounded curve subdivision** (#541, @timzifer) — depth-limited native subdivision, no stack overflow at large coordinates
- [x] **No silent draw loss without a device** (#534, @timzifer) — queueing entry points check device readiness first
- [x] **Thread safety** — idempotent `Close` (CAS), one GPU render context per `Context`
- [x] **macOS standalone GPU init** — Metal requested beside Vulkan; stencil cover pipeline valid without a session clip layout
- [x] **Dependencies** — wgpu v0.35.6, naga v0.22.7, gputypes v0.9.2, gpucontext v0.32.1

### v0.50.11 ✅ Released
- [x] **Skia AAA forward-diff pipeline** (ADR-063) — updateQuadratic/updateCubic/updateLine ported from Skia, deviation-based curve subdivision
- [x] **Forward-diff curve edges as default** — 30% faster on small paths, value-type QuadraticEdge/CubicEdge (zero per-edge heap allocs)
- [x] **SVG vector icon rendering** (#463, #464) — RenderToScene, stroke hinting, scene renderer stroke support
- [x] **Skia cubicStroke** — two-phase recursive cubic offset algorithm (+1077 LOC)
- [x] **Hairline rasterizer** — Skia/tiny-skia pattern, treatAsHairline for ≤1.0 device-pixel width
- [x] **GPU text grayscale default** (BUG-TEXT-001) — MSDF-to-mask threshold 48px → 64px
- [x] **Mask gamma correction** — Skia SkMaskGamma for light-on-dark text
- [x] **Bilinear image sampling** (BUG-ICON-001) — scene renderer, double premultiplication fix
- [x] **Miter join + sharpAngle fixes** — signed cross product, tiny-skia currIsLine/prevIsLine
- [x] **SVG retained scene lowering** (#466, @besmpl) — Document.RenderToScene vector icons
- [x] **SVG thin stroke hinting** (#467, @besmpl) — pixel-grid snapping for crisp small icons
- [x] **Portable GPU glyph-mask compositing** (#468, @besmpl) — grayscale default, ADR-060
- [x] **CFF1 outline support** (#469, @besmpl) — bounded Type 2 charstring interpreter
- [x] **Dependencies** — gogpu v0.48.3, naga v0.18.0, wgpu v0.30.34

### v0.50.5–v0.50.10 ✅ Released
- [x] **Backend-agnostic draw queue** (ADR-051) — Skia Graphite DrawList pattern
- [x] **Three-tier clip architecture** (ADR-052) — rect bounds + ClipMask snapshot
- [x] **SurfacePixelWriter zero-copy** — coordinated 3-repo fix (gg + wgpu + gogpu)
- [x] **Software backend GPU textures** — 5 latent bugs fixed for DrawGPUTexture overlays
- [x] **All 29 W3C blend modes** — Porter-Duff + Advanced Separable + HSL for Fill/Stroke
- [x] **Separate fill/stroke brushes** (ADR-055) — independent SetFillBrush/SetStrokeBrush
- [x] **MSAA external content preservation** (#455, #457) — transparent resolve + alpha-composite
- [x] **Variable font outlines under transforms** (#405) — gvar deltas + cache variation hash
- [x] **Bind group lifecycle fix** (wgpu#287) — frame-scoped release for shared encoder

### v0.50.0–v0.50.4 ✅ Released
- [x] **HVAR variable font advance parser** (ADR-050, #405) — Pure Go, ItemVariationStore, diff=0 vs skrifa
- [x] **TT GETINFO ClearType fix** — selector bits off-by-one vs skrifa/FreeType
- [x] **Composite glyph tests** — portable tests for i, j, accented characters
- [x] Dependencies: wgpu v0.30.10, gogpu v0.44.1

### v0.49.0–v0.49.6 ✅ Released
- [x] **Variable font support** (#385, ADR-044) — FontVariation API, WithVariations FaceOption
- [x] **MSAA runtime fallback** (BUG-GPU-001) — Skia Graphite pattern
- [x] **Variable font rendering/hinting fixes** — aliased, outline, go-text grid-fit
- [x] **Enterprise auto-hinter** — skrifa golden parity, 17/19 diff=0

### v0.48.7–v0.48.17 ✅ Released
- [x] HiDPI text outline fix (#361 @TuSKan), OpenType font features (#362 @TuSKan)
- [x] Glyph mask quadOffset fix, backdrop prefix sum, wgpu opaque handles
- [x] Thin strokes compute fix (#369 @TimLai666), AMD stencil workaround (#374 @lkmavi)
- [x] AMD/macOS stroke routing (#374), Metal stencil (#390 @samyfodil), glyph-mask hinting (#393 @samyfodil)

### v0.48.0–v0.48.6 ✅ Released
- [x] Text stroke (ADR-033), TextModeAliased (ADR-034), zero-alloc paint (ADR-036)
- [x] Scissor coalescing (#335 @celer), NaN safety (ADR-035), polygon rotation (#334 @rcarlier)
- [x] Stroke inner join (#354, ADR-038), fractional advances (ADR-039), SparseStripsFiller winding
- [x] SDF thin stroke fallback (ADR-040), present damage union

### v0.47.0–v0.47.4 ✅ Released
- [x] Pixel-Perfect Mode (ADR-030), text batch coalescing (ADR-031)
- [x] HiDPI damage scaling, NewPixmapFromBuffer zero-copy

### v0.46.0–v0.46.11 ✅ Released

### v0.45.2–v0.45.3 ✅ Released
- [x] GPU scene clip: transform Push/Pop fix (BUG-GG-GPU-SCENE-CLIP-001)
- [x] Rect clips → hardware scissor in GPUSceneRenderer
- [x] SetDamageTracking API (ADR-021)
- [x] Flash-and-fade damage debug overlay (GOGPU_DEBUG_DAMAGE=overlay)
- [x] Scene Append layer-aware encoding
- [x] TagStroke LineCap/LineJoin/MiterLimit fix
- [x] Software backend softwareMode flag (lazy GPU init)

### v0.44.0–v0.45.1 ✅ Released
- [x] GPU-CLIP-003a: Depth-based arbitrary path clipping (Impeller/Graphite pattern)
- [x] GPU-CLIP-003b: Vello coarse.wgsl clip tag dispatch
- [x] dc.Clip() GPU bridge + stencil-then-cover-to-depth
- [x] Four-level damage pipeline (ADR-021, ADR-020)
- [x] Adapter-aware render mode (GOGPU_RENDER_MODE)
- [x] clip_path + damage_demo examples

### v0.43.3–v0.43.7 ✅ Released
- [x] Scene fixes (CTM, transform stack, LoadOp, image index, AppendWithTranslation)
- [x] DrawGPUTextureWithOpacity, ADR-018 type-safe handles, ADR-019 render pass blit
- [x] Auto-hinter stem collapse 12px, Retina text half-size fix (#276)
- [x] deps cascade: wgpu v0.26.12, gogpu v0.31.0, naga v0.17.10

### v0.43.1–v0.43.2 ✅ Released
- [x] Blit-only fix, type-safe GPU handles (ADR-018), overlay fix, 14 enterprise tests

### Pre-1.0.0 — Public API Freeze Blockers
- [ ] **API-001: GPU handle API shape** — generics `Handle[Tag]` vs plain structs (ADR-018 follow-up). Must decide before 1.0.0 — changing after = breaking.
- [ ] **API-002: Eliminate remaining `any`** — `face any` in DrawText (circular dep), `Canvas.texture any` (internal), `PresentTexture(tex any)` (cross-package token)
- [ ] **API-003: Public API review** — full audit of exported types, methods, interfaces before freeze

### v0.43.0–v0.43.1 ✅ Released
- [x] Zero-readback compositor pipeline (ADR-015/016) — FlushPixmap, DrawGPUTextureBase, BeginGPUFrame, non-MSAA blit path
- [x] Single command buffer compositor (ADR-017, Flutter Impeller pattern) — CreateSharedEncoder + SubmitSharedEncoder
- [x] Non-MSAA blit-only fast path — 93% bandwidth reduction for compositor-only frames
- [x] FillRectCPU + Pixmap.FillRect — CPU-only rect fill bypassing GPU accelerator
- [x] FlushGPUWithViewDamage — damage-aware sub-region compositing
- [x] Blit-only black screen fix — early return skipped baseLayer-only frames
- [x] GPU texture resource leak fix — session-level persistent buffers (grow-only)
- [x] `blit_only` example — standalone non-MSAA compositor demo
- [x] Dependencies: wgpu v0.26.4, gogpu v0.29.2

### v0.42.0–v0.42.1 ✅ Released
- [x] GPU-to-GPU texture compositing — DrawGPUTexture + CreateOffscreenTexture (Flutter pattern)
- [x] Bullet-proof encoder lifecycle — defer-based safety, MinBindingSize
- [x] DrawGPUTexture deep-copy fix (v0.42.1)

### v0.41.0 ✅ Released
- [x] Per-context GPU accelerator (ARCH-GG-001, ADR-013) — Skia GrContext pattern
- [x] GPU textured quad pipeline (Tier 3) — DrawImage GPU rendering
- [x] Skia AAA pixel-perfect rasterizer — coverage diff=0 vs C++ Skia
- [x] Convex fast path (RAST-012) — 1.6x faster, zero allocs
- [x] Scene GPU auto-select — GPU rendering for retained-mode scenes
- [x] TexturePool — Flutter RenderTargetCache pattern
- [x] Per-pass View routing (PR #255) — WebGPU spec alignment
- [x] BUG-RAST-011 shadow fix (#235) — near-horizontal edge bleed eliminated

### v0.40.0–v0.40.1 ✅ Released
- [x] Alpha mask API — per-shape, per-layer, luminance, GPU interface (v0.40.0)
- [x] Adreno Vulkan fix — packed blend stack + PIXELS_PER_THREAD=4 (#252)
- [x] Vello compute clip pipeline — SceneElement BeginClip/EndClip (ADR-012)
- [x] Buffer.Map API migration, deps update (wgpu v0.25.1, naga v0.17.4)
- [x] Removed incorrect gogpu dependency from go.mod

### v0.39.0–v0.39.4 ✅ Released
- [x] Path SOA representation — zero per-verb allocs (ADR-010)
- [x] Zero-alloc rasterizer — FillRect/FillCircle 0 allocs/op
- [x] Comprehensive allocation reduction (gradients, scene, stroke, worker pool)
- [x] 3 dead naga SPIR-V workarounds removed (GPU golden verified)
- [x] Clear() API fix (#227), MSDF Retina fix (#247), ParseHex (#237)
- [x] dashQuad/dashCubic off-by-one fix

### v0.37.4–v0.38.1 ✅ Released
- [x] Separate deviceMatrix from user CTM (#218), test coverage 81.5%
- [x] Enterprise SVG renderer, SVG path parser, ClearType LCD pipeline
- [x] DrawImage rotation fix (#224), GLES blit fix (#226)

### v0.37.0–v0.37.3 ✅ Released
- [x] Migrate internal/gpu from hal to wgpu public API (zero hal imports)
- [x] Explicit SetViewport in all GPU render passes (#171)
- [x] Universal `ggcanvas.Render()` — one call, all backends
- [x] GLES/Software backend support
- [x] Pipeline clip recreation fix
- [x] naga v0.14.7–v0.14.8, wgpu v0.21.0–v0.21.3

### v0.36.0–v0.36.4 ✅ Released
- [x] GPU Glyph Mask Cache (Tier 6) — CPU rasterize → R8 alpha atlas → GPU composite
- [x] RoundRectShape with SDF tile rendering
- [x] BeginClip/EndClip in tile renderer
- [x] Font hinting (auto-hinter ≤48px), ClearType LCD infrastructure
- [x] GPU scissor rect clipping (GPU-CLIP-001)
- [x] GPU RRect SDF clip in fragment shaders (GPU-CLIP-002)
- [x] naga MSL buffer(0) collision fix (v0.14.7)

### v0.33.0–v0.35.3 ✅ Released
- [x] Text DPI scaling, MSDF fixes, TextMode API, vector text
- [x] HiDPI/Retina platform support (gogpu v0.23.0+)
- [x] MSDF atlas FontID collision fix

### v0.25.0–v0.32.1 ✅ Released
- [x] Vello tile-based AA, architecture refactor, GPU acceleration
- [x] Five-tier GPU rendering, MSDF text, Vello 9-stage compute
- [x] Smart multi-engine rasterizer, CoverageFiller, RasterizerMode
- [x] Text API redesign, CPU text transform, Recording System

### v1.0.0 — Production Release (see roadmap above)

---

## Post-1.0 Vision

| Theme | Description | Reference |
|-------|-------------|-----------|
| **3D integration** | Scene graph bridge to gogpu/g3d (PBR, glTF) | Skia → Filament |
| **Compute shaders for 2D** | Full Vello compute pipeline on GPU (all 9 stages) | linebender/vello |
| **SIMD rasterization** | `goexperiment.simd` for CPU path (AVX-512/NEON) | GoMLX PackGEMM |
| **Animation primitives** | Easing, spring physics, path interpolation | Flutter AnimationController |
| **Accessibility** | Screen reader text extraction, contrast analysis | Skia SkAnnotation |
| **Color management** | ICC profiles, Display P3, wide gamut | Skia SkColorSpace |

---

## Architecture

```
                        gg (Public API)
                             │
         ┌───────────────────┼───────────────────┐
         │                   │                   │
   Immediate Mode       Retained Mode        Resources
   (Context API)      (scene.Renderer)    (Images, Fonts)
         │                   │                   │
         │              orchestration            │
         │         (tiles, workers, cache)       │
         │                   │                   │
         └───────────────────┼───────────────────┘
                             │ delegation
              ┌──────────────┴──────────────┐
              │                             │
      SoftwareRenderer                GPUAccelerator
      (always available)              (opt-in via gpu/)
              │                             │
    internal/raster              internal/gpu (seven-tier)
                                 ├── Tiers 1-4, 6 (render pass)
                                 └── Tier 5 (compute pipeline)
```

---

## Released Versions

| Version | Date | Highlights |
|---------|------|------------|
| **v0.50.11** | 2026-08 | Forward-diff curve edges (ADR-063), SVG vector icons (#463), cubicStroke, hairline rasterizer, CFF1 outlines, portable glyph-mask, thin stroke hinting (@besmpl ×4) |
| v0.50.5–10 | 2026-07 | Draw queue (ADR-051), three-tier clip (ADR-052), 29 blend modes, separate brushes (ADR-055), external content preservation, variable font transforms |
| v0.50.0–4 | 2026-07 | HVAR advance parser (ADR-050), composite DoS hardening, tiered GPU, CI golden tests |
| v0.49.0–6 | 2026-06 | Variable font support (#385, ADR-044), MSAA fallback, auto-hinter skrifa parity |
| v0.48.7–17 | 2026-05–06 | HiDPI (#361), AMD stencil (#374), Metal stencil (#390), glyph-mask hinting (#393) |
| v0.48.0–6 | 2026-05 | Text stroke (ADR-033), aliased text (ADR-034), stroke inner join, SDF thin stroke |
| v0.47.0–4 | 2026-05 | Pixel-Perfect Mode (ADR-030), text batch coalescing, HiDPI damage |
| v0.46.0–11 | 2026-05 | CJK (ADR-027), damage pipeline (ADR-026), scene text (ADR-022), LCD auto-detect |
| v0.43.0–v0.45.4 | 2026-04 | Compositor APIs, single command buffer, damage pipeline, GPU clips |
| **v0.42.0** | 2026-04 | GPU texture compositing (DrawGPUTexture + CreateOffscreenTexture), Flutter pattern |
| v0.41.0–2 | 2026-04 | Per-context GPU (ADR-013), Tier 3 textured quad, Skia AAA, ImageCache genID, text kerning |
| v0.40.1 | 2026-04 | Adreno fix (#252), Vello compute clip, Buffer.Map, deps update |
| v0.40.0 | 2026-04 | Alpha mask API — per-shape, per-layer, luminance, GPU |
| v0.39.0–4 | 2026-04 | Path SOA (ADR-010), zero-alloc rasterizer, MSDF Retina fix |
| v0.38.0–2 | 2026-03 | SVG renderer, Clear() fix (#227), DrawImage rotation (#224) |
| **v0.37.4** | 2026-03 | Separate deviceMatrix/userMatrix (#218), test coverage 81.5% |
| v0.37.3 | 2026-03 | Universal `ggcanvas.Render()`, GLES/Software support |
| v0.37.2 | 2026-03 | Pipeline clip recreation + wgpu v0.21.2 validation |
| v0.37.1 | 2026-03 | wgpu v0.21.1, gogpu v0.24.2 |
| v0.37.0 | 2026-03 | wgpu public API migration, SetViewport fix (#171), naga v0.14.7 |
| v0.36.4 | 2026-03 | GPU RRect SDF clip (GPU-CLIP-002), ClipRoundRect API |
| v0.36.0–3 | 2026-03 | Glyph Mask Tier 6, RoundRectShape, scissor clip, font hinting, ClearType |
| v0.35.x | 2026-03 | MSDF atlas fixes, text DPI scaling |
| v0.34.x | 2026-03 | HiDPI/Retina support, diagnostic logging |
| v0.33.x | 2026-03 | TextMode API, MSDF quality improvements |
| v0.32.x | 2026-02 | Smart multi-engine rasterizer, CPU text transform |
| v0.31.x | 2026-02 | Text API redesign, DrawStringWrapped |
| v0.30.x | 2026-02 | Vello 9-stage compute pipeline |
| v0.29.x | 2026-02 | GPU MSDF text, scene.Renderer delegation |
| v0.28.x | 2026-02 | Three-tier GPU rendering, RenderDirect |
| v0.27.x | 2026-02 | SDF GPU acceleration, compute shaders |
| v0.25–26 | 2026-02 | Vello AA rasterizer, architecture refactor |
| v0.1–24 | 2025-12 – 2026-02 | Core features, GPU backend, text, images, recording |

→ **See [CHANGELOG.md](CHANGELOG.md) for detailed release notes**

---

## Contributing

We welcome contributions! Priority areas:

1. **API Feedback** — Try the library and report pain points
2. **Test Cases** — Expand test coverage
3. **Examples** — Real-world usage examples
4. **Documentation** — Improve docs and guides
5. **Performance** — Benchmark and optimize hot paths

See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines.

---

## Non-Goals

- **3D graphics** — See gogpu/gogpu
- **Animation system** — Application layer concern
- **GUI widgets** — See gogpu/ui (planned)

---

## License

MIT License — see [LICENSE](LICENSE) for details.
