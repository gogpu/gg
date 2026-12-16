package text

import (
	"encoding/binary"
	"testing"
)

func covFormat1(glyphs ...uint16) []byte {
	b := putU16(nil, 1)
	b = putU16(b, uint16(len(glyphs)))
	for _, g := range glyphs {
		b = putU16(b, g)
	}
	return b
}

func singlePosSubtable() []byte {
	cov := covFormat1(1)
	b := make([]byte, 6+len(cov))
	binary.BigEndian.PutUint16(b[0:2], 1)
	binary.BigEndian.PutUint16(b[2:4], 6)
	copy(b[6:], cov)
	return b
}

func pairPosFormat1Subtable() []byte {
	cov := covFormat1(1)
	b := make([]byte, 10+len(cov))
	binary.BigEndian.PutUint16(b[0:2], 1)
	binary.BigEndian.PutUint16(b[2:4], 10)
	copy(b[10:], cov)
	return b
}

func TestPrepareLayoutSkipsBrokenTables(t *testing.T) {
	if _, _, ok := unwrapOTExtension(nil); ok {
		t.Fatal("short extension accepted")
	}
	if _, _, ok := unwrapOTExtension([]byte{0, 2, 0, 1, 0, 0, 0, 8}); ok {
		t.Fatal("non-format-1 extension accepted")
	}
	if _, _, ok := unwrapOTExtension([]byte{0, 1, 0, 1, 0, 0, 0, 9}); ok {
		t.Fatal("extension offset past the table accepted")
	}
	// 2^31 must be rejected as an unsigned offset. On a 32-bit target the old
	// int() conversion wraps negative and the comparison would accept it.
	high := []byte{0, 1, 0, 1, 0x80, 0, 0, 0}
	if _, _, ok := unwrapOTExtension(high); ok {
		t.Fatal("extension offset 2^31 accepted")
	}

	if ready := prepareGPOSLookup(&otLookup{lookupType: 9, subtables: [][]byte{{0, 2}}}); len(ready) != 0 {
		t.Fatalf("broken GPOS extension kept %d subtables", len(ready))
	}
	if ready := prepareGPOSLookup(&otLookup{lookupType: 5, subtables: [][]byte{singlePosSubtable()}}); len(ready) != 0 {
		t.Fatalf("unsupported GPOS lookup kept %d subtables", len(ready))
	}
	if _, ok := prepareGPOSSubtable(1, []byte{0, 1, 0, 100, 0, 0}); ok {
		t.Fatal("single pos with a coverage offset past the table accepted")
	}
	if _, ok := prepareGPOSSubtable(3, singlePosSubtable()); ok {
		t.Fatal("GPOS type 3 accepted")
	}

	ready := prepareGPOSLookup(&otLookup{lookupType: 1, subtables: [][]byte{singlePosSubtable()}})
	if len(ready) != 1 || ready[0].cov == nil {
		t.Fatalf("single pos = %+v", ready)
	}
	applyPreparedPos(&ready[0], []shapingGlyph{{gid: 1}}, make([]gposAdjustment, 1))
	applyPreparedPos(&otSubtable{lookupType: 8}, nil, nil)
	applySinglePos([]byte{0, 1}, nil, nil, nil)

	if _, ok := preparePairPos([]byte{0}); ok {
		t.Fatal("short pair pos accepted")
	}
	if _, ok := preparePairPos([]byte{0, 1, 0, 0}); ok {
		t.Fatal("truncated pair pos format 1 accepted")
	}
	overflow := make([]byte, 10)
	binary.BigEndian.PutUint16(overflow[0:2], 1)
	binary.BigEndian.PutUint16(overflow[8:10], 5)
	if _, ok := preparePairPos(overflow); ok {
		t.Fatal("pair pos whose pair-set offsets do not fit accepted")
	}
	badCov := make([]byte, 10)
	binary.BigEndian.PutUint16(badCov[0:2], 1)
	binary.BigEndian.PutUint16(badCov[2:4], 50)
	if _, ok := preparePairPos(badCov); ok {
		t.Fatal("pair pos format 1 with a bad coverage offset accepted")
	}
	pair, ok := preparePairPos(pairPosFormat1Subtable())
	if !ok || pair.cov == nil {
		t.Fatal("pair pos format 1 rejected")
	}
	applyPreparedPos(&pair, []shapingGlyph{{gid: 1}, {gid: 2}}, make([]gposAdjustment, 2))
	applyPairPosFormat1([]byte{0, 1}, pair.cov, nil, nil)

	if _, ok := preparePairPos([]byte{0, 2}); ok {
		t.Fatal("truncated pair pos format 2 accepted")
	}
	badClass := make([]byte, 16)
	binary.BigEndian.PutUint16(badClass[0:2], 2)
	binary.BigEndian.PutUint16(badClass[2:4], 100)
	binary.BigEndian.PutUint16(badClass[8:10], 100)
	binary.BigEndian.PutUint16(badClass[10:12], 100)
	if _, ok := preparePairPos(badClass); ok {
		t.Fatal("pair pos format 2 with offsets past the table accepted")
	}
	// Offsets land on a two-byte tail, which is too short to be a Coverage or ClassDef.
	unparsed := make([]byte, 18)
	binary.BigEndian.PutUint16(unparsed[0:2], 2)
	binary.BigEndian.PutUint16(unparsed[2:4], 16)
	binary.BigEndian.PutUint16(unparsed[8:10], 16)
	binary.BigEndian.PutUint16(unparsed[10:12], 16)
	if _, ok := preparePairPos(unparsed); ok {
		t.Fatal("pair pos format 2 with unparsable class tables accepted")
	}
	if _, ok := preparePairPos([]byte{0, 9, 0, 0}); ok {
		t.Fatal("unknown pair pos format accepted")
	}

	if _, ok := coverageAt([]byte{0, 1}, 6); ok {
		t.Fatal("short coverage header accepted")
	}
	if _, ok := coverageAt([]byte{0, 1, 0, 100, 0, 0}, 6); ok {
		t.Fatal("coverage offset past the table accepted")
	}
	if _, ok := coverageAt([]byte{0, 1, 0, 4, 0, 0}, 6); ok {
		t.Fatal("unparsable coverage accepted")
	}

	if ready := prepareGSUBLookup(&otLookup{lookupType: 7, subtables: [][]byte{{0, 2}}}); len(ready) != 0 {
		t.Fatalf("broken GSUB extension kept %d subtables", len(ready))
	}
	if _, ok := prepareGSUBSubtable(1, []byte{0, 1, 0, 100, 0, 0}); ok {
		t.Fatal("GSUB subtable with a bad coverage offset accepted")
	}
	if _, ok := prepareGSUBSubtable(5, singlePosSubtable()); ok {
		t.Fatal("GSUB type 5 accepted")
	}
	cov := parseCoverage(covFormat1(1))
	if cov == nil {
		t.Fatal("coverage")
	}
	glyphs := []shapingGlyph{{gid: 1}}
	if got := applyPreparedSubst(&otSubtable{lookupType: 2, data: []byte{0, 1}, cov: cov}, glyphs); len(got) != 1 {
		t.Fatalf("short multiple subst changed the buffer: %+v", got)
	}
	if got := applyPreparedSubst(&otSubtable{lookupType: 3, data: []byte{0, 1}, cov: cov}, glyphs); len(got) != 1 {
		t.Fatalf("short alternate subst changed the buffer: %+v", got)
	}
	if got := applyPreparedSubst(&otSubtable{lookupType: 9, cov: cov}, glyphs); len(got) != 1 || got[0].gid != 1 {
		t.Fatalf("unsupported subst = %+v", got)
	}
}
