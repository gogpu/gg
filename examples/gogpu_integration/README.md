# GoGPU + gg Integration Example

Renders animated 2D graphics with [gg](https://github.com/gogpu/gg) inside a
[gogpu](https://github.com/gogpu/gogpu) GPU-accelerated window using the
`ggcanvas` integration package.

Uses **event-driven rendering** with `AnimationToken` — 0% CPU when paused,
VSync rendering while animating. Press **Space** to pause/resume.

**Requirements:** Go 1.27 or newer

## Architecture

```
gg.Context (2D draw calls)
    ↓
ggcanvas.Canvas (dirty tracking, deferred texture destruction)
    ↓  RenderDirect (zero-copy to surface)
gogpu.Context (GPU rendering)
    ↓
Window (Vulkan / Metal / DX12)
```

### Six-Tier GPU Rendering

The example showcases GPU rendering tiers:

| Tier | Shapes | Technique |
|------|--------|-----------|
| **SDF** | Circles, rounded rect | Signed Distance Field per-pixel |
| **Convex** | Triangle, pentagon, hexagon | Fan tessellation, single draw call |
| **Stencil+Cover** | Star, curved paths | Stencil buffer winding + cover fill |
| **MSDF Text** | Title, labels, FPS counter | Multi-channel SDF resolution-independent text |

## Run

```bash
go run .
```

The example opens an 800×600 window with animated shapes.
Press **Space** to pause (0% CPU idle) and resume (VSync ~60fps).

## Requirements

This example builds against the gg, gogpu and gpucontext versions pinned in
[`go.mod`](go.mod).
