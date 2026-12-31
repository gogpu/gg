//go:build !nogpu

package gpu

import (
	"testing"

	"github.com/gogpu/naga/ir"
	"github.com/gogpu/naga/wgsl"
)

// WebGPU validates the shader's aligned struct size against minBindingSize
// at pipeline creation. Checking the uploaded bytes alone misses WGSL padding.
func TestImageUniformLayout(t *testing.T) {
	module, _, err := wgsl.Parse(texturedQuadShaderSource, wgsl.ParseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range module.Types {
		if typ.Name != "ImageUniforms" {
			continue
		}
		layout, ok := typ.Inner.(ir.StructType)
		if !ok {
			t.Fatal("ImageUniforms is not a struct")
		}
		if layout.Span != imageUniformSize {
			t.Fatalf("ImageUniforms spans %d bytes, bind group declares %d", layout.Span, imageUniformSize)
		}
		return
	}
	t.Fatal("ImageUniforms not found in textured quad shader")
}
