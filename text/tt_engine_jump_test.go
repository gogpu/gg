// TrueType bytecode jump-target regression tests (P1-FONT-010).
package text

import (
	"errors"
	"testing"
)

// A relative jump whose target lies before the program start must return an
// error, not move the decoder pc below zero.
func TestTTHint_JumpTargetOutOfRange(t *testing.T) {
	tests := []struct {
		name string
		code []byte
	}{
		{
			// PUSHW[0] -1000; PUSHB[0] 1; JROT — jumps before the program start.
			name: "jrot_backward_past_start",
			code: []byte{opPUSHW000, 0xFC, 0x18, opPUSHB000, 1, opJROT},
		},
		{
			// PUSHW[0] -1000; PUSHB[0] 0; JROF — jump taken on false.
			name: "jrof_backward_past_start",
			code: []byte{opPUSHW000, 0xFC, 0x18, opPUSHB000, 0, opJROF},
		},
		{
			// PUSHW[0] -1000; JMPR — unconditional.
			name: "jmpr_backward_past_start",
			code: []byte{opPUSHW000, 0xFC, 0x18, opJMPR},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEngine()
			e.setFontCode(tt.code)
			err := e.run()
			if err == nil {
				t.Fatal("run: expected an error for a jump before the program start")
			}
			var he *ttHintError
			if !errors.As(err, &he) || he.kind != ttErrInvalidJump {
				t.Fatalf("run error = %v, want ttErrInvalidJump", err)
			}
		})
	}
}

func TestTTHint_ForwardJumpAllowed(t *testing.T) {
	e := newTestEngine()
	// PUSHB[0] 3 (offset), PUSHB[0] 1 (cond), JROT → target = 5 + (3-1) = 7.
	// Bytes 5-6 are skipped; execution resumes at 7 (PUSHB[0] 7).
	code := []byte{
		opPUSHB000, 3,
		opPUSHB000, 1,
		opJROT,
		opPUSHB000, 99, // skipped
		opPUSHB000, 7,
	}
	e.setFontCode(code)
	if err := e.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	v, err := e.valueStack.pop()
	if err != nil {
		t.Fatalf("pop: %v", err)
	}
	if v != 7 {
		t.Errorf("stack top = %d, want 7", v)
	}
}
