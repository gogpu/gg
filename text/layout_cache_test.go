package text

import (
	"encoding/binary"
	"os"
	"testing"
)

func putU16(b []byte, v uint16) []byte {
	var tmp [2]byte
	binary.BigEndian.PutUint16(tmp[:], v)
	return append(b, tmp[:]...)
}

// syntheticPairPosFormat2 builds a GPOS PairPos format 2 subtable whose
// ClassDef format 2 tables are large enough that re-parsing them allocates.
// Glyph 5 followed by glyph 7 gets an x advance of -20.
func syntheticPairPosFormat2() []byte {
	b := make([]byte, 16)
	binary.BigEndian.PutUint16(b[0:2], 2)
	binary.BigEndian.PutUint16(b[4:6], 0x0004) // xAdvance
	binary.BigEndian.PutUint16(b[12:14], 1)
	binary.BigEndian.PutUint16(b[14:16], 1)
	b = putU16(b, 0xFFEC) // xAdvance -20

	covAt := len(b)
	b = putU16(b, 2) // Coverage format 2
	b = putU16(b, 64)
	for i := range 64 {
		start := uint16(5 + i*3)
		b = putU16(b, start)
		b = putU16(b, start)
		b = putU16(b, uint16(i))
	}

	classDef := func(glyph, class uint16) {
		b = putU16(b, 2) // ClassDef format 2
		b = putU16(b, 64)
		for i := range 64 {
			start := uint16(int(glyph) + i*3)
			b = putU16(b, start)
			b = putU16(b, start)
			b = putU16(b, class)
		}
	}
	cd1At := len(b)
	classDef(5, 0)
	cd2At := len(b)
	classDef(7, 0)

	binary.BigEndian.PutUint16(b[2:4], uint16(covAt))
	binary.BigEndian.PutUint16(b[8:10], uint16(cd1At))
	binary.BigEndian.PutUint16(b[10:12], uint16(cd2At))
	return b
}

func wrapGPOSExtension(inner []byte, innerType uint16) []byte {
	b := make([]byte, 8+len(inner))
	binary.BigEndian.PutUint16(b[0:2], 1)
	binary.BigEndian.PutUint16(b[2:4], innerType)
	binary.BigEndian.PutUint32(b[4:8], 8)
	copy(b[8:], inner)
	return b
}

func TestPairPosFormat2DoesNotReparseClassDef(t *testing.T) {
	inner := syntheticPairPosFormat2()
	lu := otLookup{lookupType: 9, subtables: [][]byte{wrapGPOSExtension(inner, 2)}}
	ready := prepareGPOSLookup(&lu)
	if len(ready) != 1 || ready[0].class1 == nil || ready[0].class2 == nil || ready[0].cov == nil {
		t.Fatalf("prepared subtable = %+v", ready)
	}

	glyphs := []shapingGlyph{{gid: 5}, {gid: 7}}
	adj := make([]gposAdjustment, 2)
	applyPreparedPos(&ready[0], glyphs, adj)
	if adj[0].xAdvance != -20 {
		t.Fatalf("xAdvance = %d, want -20", adj[0].xAdvance)
	}

	allocs := testing.AllocsPerRun(50, func() {
		applyPreparedPos(&ready[0], glyphs, adj)
	})
	if allocs != 0 {
		t.Fatalf("apply allocs = %v, want 0", allocs)
	}
}

func syntheticSingleSubst() []byte {
	b := make([]byte, 6)
	binary.BigEndian.PutUint16(b[0:2], 1)
	binary.BigEndian.PutUint16(b[4:6], 3) // delta
	covAt := len(b)
	b = putU16(b, 2) // Coverage format 2
	b = putU16(b, 32)
	for i := range 32 {
		b = putU16(b, uint16(4+i))
		b = putU16(b, uint16(4+i))
		b = putU16(b, uint16(i))
	}
	binary.BigEndian.PutUint16(b[2:4], uint16(covAt))
	return b
}

func TestSingleSubstDoesNotReparseCoverage(t *testing.T) {
	raw := wrapGPOSExtension(syntheticSingleSubst(), 1)
	// GSUB extension is the same header shape as GPOS extension.
	lu := otLookup{lookupType: 7, subtables: [][]byte{raw}}
	ready := prepareGSUBLookup(&lu)
	if len(ready) != 1 || ready[0].lookupType != 1 || ready[0].cov == nil {
		t.Fatalf("prepared subtable = %+v", ready)
	}

	glyphs := []shapingGlyph{{gid: 4, cluster: 0}}
	got := applyPreparedSubst(&ready[0], glyphs)
	if got[0].gid != 7 {
		t.Fatalf("gid = %d, want 7", got[0].gid)
	}

	fresh := []shapingGlyph{{gid: 4, cluster: 0}}
	allocs := testing.AllocsPerRun(50, func() {
		_ = applyPreparedSubst(&ready[0], fresh)
	})
	if allocs != 0 {
		t.Fatalf("apply allocs = %v, want 0", allocs)
	}
}

func TestNotoSerifShapeReusesLayoutTables(t *testing.T) {
	data, err := os.ReadFile("testdata/notoserif_autohint_shaping.ttf")
	if err != nil {
		t.Skip("NotoSerif test font not available")
	}
	source, err := NewFontSource(data, WithParser("own"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })

	shaper := NewOwnShaper()
	face := source.Face(16)
	first := shaper.Shape("office", face)
	second := shaper.Shape("office", face)
	if len(first) == 0 || len(first) != len(second) {
		t.Fatalf("glyph counts %d and %d", len(first), len(second))
	}
	for i := range first {
		if first[i].GID != second[i].GID || first[i].XAdvance != second[i].XAdvance {
			t.Fatalf("glyph %d changed: %+v vs %+v", i, first[i], second[i])
		}
	}

	// v0.52.9 parsed Coverage and ClassDef on every Shape of this font:
	// 17 allocs and 408 bytes for "A".
	allocs := testing.AllocsPerRun(50, func() {
		_ = shaper.Shape("A", face)
	})
	if allocs > 14 {
		t.Fatalf("allocs/shape = %v, want <= 14", allocs)
	}
}
