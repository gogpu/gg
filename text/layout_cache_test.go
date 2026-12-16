package text

import (
	"encoding/binary"
	"os"
	"sort"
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

func putU32(b []byte, v uint32) []byte {
	var tmp [4]byte
	binary.BigEndian.PutUint32(tmp[:], v)
	return append(b, tmp[:]...)
}

func buildSFNT(tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	for tag := range tables {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	n := len(tags)
	header := 12 + 16*n
	var body []byte
	offsets := make([]int, n)
	for i, tag := range tags {
		offsets[i] = header + len(body)
		body = append(body, tables[tag]...)
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
	}
	out := putU32(nil, 0x00010000)
	out = putU16(out, uint16(n))
	out = putU16(out, 0)
	out = putU16(out, 0)
	out = putU16(out, 0)
	for i, tag := range tags {
		out = append(out, tag...)
		out = putU32(out, 0)
		out = putU32(out, uint32(offsets[i]))
		out = putU32(out, uint32(len(tables[tag])))
	}
	return append(out, body...)
}

func latinACmap() []byte {
	sub := make([]byte, 32)
	binary.BigEndian.PutUint16(sub[0:2], 4)
	binary.BigEndian.PutUint16(sub[2:4], 32)
	binary.BigEndian.PutUint16(sub[6:8], 4) // segCountX2
	binary.BigEndian.PutUint16(sub[14:16], 0x41)
	binary.BigEndian.PutUint16(sub[16:18], 0xFFFF)
	binary.BigEndian.PutUint16(sub[20:22], 0x41)
	binary.BigEndian.PutUint16(sub[22:24], 0xFFFF)
	var deltaA int16 = 5 - 0x41
	binary.BigEndian.PutUint16(sub[24:26], uint16(deltaA))
	binary.BigEndian.PutUint16(sub[26:28], 1)
	cmap := make([]byte, 12+len(sub))
	binary.BigEndian.PutUint16(cmap[2:4], 1)
	binary.BigEndian.PutUint16(cmap[4:6], 3) // Windows
	binary.BigEndian.PutUint16(cmap[6:8], 1) // Unicode BMP
	binary.BigEndian.PutUint32(cmap[8:12], 12)
	copy(cmap[12:], sub)
	return cmap
}

func gposClassKern(subtable []byte) []byte {
	// Script 'latn' → default LangSys → feature 'kern' → lookup type 2.
	var b []byte
	b = putU16(b, 1) // major
	b = putU16(b, 0) // minor
	b = putU16(b, 0) // scriptList, patched
	b = putU16(b, 0) // featureList, patched
	b = putU16(b, 0) // lookupList, patched

	scriptList := len(b)
	b = putU16(b, 1)
	b = append(b, 'l', 'a', 't', 'n')
	b = putU16(b, 8) // Script at scriptList+8
	b = putU16(b, 4) // default LangSys
	b = putU16(b, 0) // no extra languages
	b = putU16(b, 0) // lookupOrder
	b = putU16(b, 0xFFFF)
	b = putU16(b, 1)
	b = putU16(b, 0) // feature index 0

	featureList := len(b)
	b = putU16(b, 1)
	b = append(b, 'k', 'e', 'r', 'n')
	b = putU16(b, 8)
	b = putU16(b, 0) // featureParams
	b = putU16(b, 1)
	b = putU16(b, 0) // lookup index 0

	lookupList := len(b)
	b = putU16(b, 1)
	b = putU16(b, 4) // Lookup at lookupList+4
	b = putU16(b, 2) // pair positioning
	b = putU16(b, 0) // flag
	b = putU16(b, 1) // one subtable
	b = putU16(b, 8) // subtable at lookup+8
	b = append(b, subtable...)

	binary.BigEndian.PutUint16(b[4:6], uint16(scriptList))
	binary.BigEndian.PutUint16(b[6:8], uint16(featureList))
	binary.BigEndian.PutUint16(b[8:10], uint16(lookupList))
	return b
}

func classKernFont() []byte {
	head := make([]byte, 20)
	binary.BigEndian.PutUint16(head[18:20], 1024)
	maxp := make([]byte, 6)
	binary.BigEndian.PutUint16(maxp[4:6], 8)
	hhea := make([]byte, 36)
	binary.BigEndian.PutUint16(hhea[34:36], 1)
	hmtx := putU16(putU16(nil, 512), 0)
	return buildSFNT(map[string][]byte{
		"head": head,
		"maxp": maxp,
		"cmap": latinACmap(),
		"hhea": hhea,
		"hmtx": hmtx,
		"GPOS": gposClassKern(syntheticPairPosFormat2()),
	})
}

func TestShapeDoesNotReparseClassDefOrCoverage(t *testing.T) {
	source, err := NewFontSource(classKernFont(), WithParser("own"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	shaper := NewOwnShaper()
	face := source.Face(16)

	layoutClassDefFormat2Parses.Store(0)
	layoutCoverageFormat2Parses.Store(0)
	first := shaper.Shape("AA", face)
	if layoutClassDefFormat2Parses.Load() == 0 || layoutCoverageFormat2Parses.Load() == 0 {
		t.Fatalf("first shape parsed classdef=%d coverage=%d, want both",
			layoutClassDefFormat2Parses.Load(), layoutCoverageFormat2Parses.Load())
	}
	if len(first) != 2 || first[0].XAdvance >= first[1].XAdvance {
		t.Fatalf("kerned advances = %+v", first)
	}

	layoutClassDefFormat2Parses.Store(0)
	layoutCoverageFormat2Parses.Store(0)
	second := shaper.Shape("AA", face)
	if layoutClassDefFormat2Parses.Load() != 0 || layoutCoverageFormat2Parses.Load() != 0 {
		t.Fatalf("second shape parsed classdef=%d coverage=%d",
			layoutClassDefFormat2Parses.Load(), layoutCoverageFormat2Parses.Load())
	}
	if len(second) != 2 || second[0].GID != first[0].GID || second[0].XAdvance != first[0].XAdvance {
		t.Fatalf("second = %+v, first = %+v", second, first)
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
