// Malformed-font regression tests for table-parser bounds panics (P1-FONT-011).
package text

import "testing"

// hhea.numberOfHMetrics larger than maxp.numGlyphs previously indexed past the
// LSB array in parseHmtx.
func TestParseHmtx_RejectsMoreMetricsThanGlyphs(t *testing.T) {
	const numHMtx = 65535
	data := make([]byte, numHMtx*4)
	for i := 0; i < numHMtx; i++ {
		data[i*4] = 0x01
	}
	if _, _, err := parseHmtx(data, numHMtx, 1); err == nil {
		t.Fatal("parseHmtx(numHMtx=65535, numGlyphs=1) = nil error, want an error")
	}

	// A well-formed table is still accepted.
	valid := []byte{0x02, 0x58, 0x00, 0x32} // advance 600, lsb 50
	advances, lsbs, err := parseHmtx(valid, 1, 1)
	if err != nil {
		t.Fatalf("parseHmtx(valid): %v", err)
	}
	if len(advances) != 1 || advances[0] != 600 || len(lsbs) != 1 || lsbs[0] != 50 {
		t.Errorf("parseHmtx(valid) = %v, %v, want [600], [50]", advances, lsbs)
	}
}

// A kern subtable shorter than its 6-byte header previously produced a
// reversed slice in parseKernFormat0.
func TestParseKern_RejectsShortSubtable(t *testing.T) {
	// version 0, one subtable; subtable length is 0 (malformed — less than the
	// 6-byte subtable header) with horizontal format-0 coverage.
	data := []byte{
		0, 0, // version
		0, 1, // nTables
		0, 0, // subtable version
		0, 0, // length = 0 (malformed)
		0, 1, // coverage: horizontal, format 0
	}
	if k := parseKern(data); k != nil {
		t.Fatalf("parseKern(short subtable) = %v, want nil", k)
	}
}

type testCoverage struct{ gid uint16 }

func (c testCoverage) contains(glyphID uint16) (int, bool) {
	if glyphID == c.gid {
		return 0, true
	}
	return 0, false
}

// A GPOS SinglePos format 2 subtable cut to 6-7 bytes previously read
// data[6:8] out of range.
func TestApplySinglePos_ShortFormat2Subtable(t *testing.T) {
	for _, n := range []int{6, 7} {
		// Format 2 header is format(2) + coverageOffset(2) + valueFormat(2) +
		// valueCount(2) = 8 bytes; a 6- or 7-byte slice must be ignored, not read.
		data := make([]byte, n)
		data[1] = 2 // posFormat = 2
		glyphs := []shapingGlyph{{gid: 1}}
		adj := make([]gposAdjustment, 1)
		applySinglePos(data, testCoverage{gid: 1}, glyphs, adj)
		if adj[0] != (gposAdjustment{}) {
			t.Errorf("len %d: adj[0] = %+v, want zero adjustment", n, adj[0])
		}
	}
}
