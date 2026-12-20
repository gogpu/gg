# Mandelbrot Example

Renders the Mandelbrot set in a GPU compute shader (`mandelbrot.wgsl`) and zooms
into preset regions of the set, shown in a [gogpu](https://github.com/gogpu/gogpu)
window with the FPS and magnification overlay drawn by
[gg](https://github.com/gogpu/gg).

**Requirements:** Go 1.27 or newer

## Run

```bash
go run .
```

`-target` picks the point of interest: `spiral` (default), `elephant`,
`lightning`, `seahorse`, `scepter` or `spider`. The same points are in the
window's Points menu.

## Requirements

This example builds against the gg, gogpu, wgpu and gpucontext versions pinned
in [`go.mod`](go.mod).

## Origin

Moved from `gogpu/examples/mandelbrot`; originally added by @jbunds in
[gogpu#438](https://github.com/gogpu/gogpu/pull/438). `fonts.go` adapts the
system-font loader of `examples/gogpu_integration`.
