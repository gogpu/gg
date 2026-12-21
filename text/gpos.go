// GPOS table parser and glyph positioning engine.
//
// Implements OpenType GPOS (Glyph Positioning) table parsing and application.
// Supported lookup types:
//
//   - Type 1: Single adjustment (position a single glyph)
//   - Type 2: Pair adjustment (kerning: position two adjacent glyphs)
//   - Format 1: Specific pair list
//   - Format 2: Class-based pairs
//   - Type 9: Extension positioning (wrapper for above types in large fonts)
//
// Reference: https://learn.microsoft.com/en-us/typography/opentype/spec/gpos
//
// This file is part of Phase 5 (ADR-048: Pure Go Font Stack).
package text

import "encoding/binary"

// gposTable holds parsed GPOS data ready for positioning.
type gposTable struct {
	scripts  []otScript
	features []otFeature
	lookups  []otLookup
}

// parseGPOS parses the raw GPOS table data.
func parseGPOS(data []byte) *gposTable {
	hdr, ok := parseOTLayoutHeader(data)
	if !ok {
		return nil
	}

	var g gposTable
	if int(hdr.scriptListOffset) < len(data) {
		g.scripts = parseScriptList(data[hdr.scriptListOffset:])
	}
	if int(hdr.featureListOffset) < len(data) {
		g.features = parseFeatureList(data[hdr.featureListOffset:])
	}
	if int(hdr.lookupListOffset) < len(data) {
		g.lookups = parseLookupList(data[hdr.lookupListOffset:])
	}
	prepareGPOSLookups(g.lookups)
	return &g
}

// prepareGPOSLookups parses Coverage and ClassDef for every subtable once.
func prepareGPOSLookups(lookups []otLookup) {
	for i := range lookups {
		lookups[i].ready = prepareGPOSLookup(&lookups[i])
	}
}

func prepareGPOSLookup(lu *otLookup) []otSubtable {
	out := make([]otSubtable, 0, len(lu.subtables))
	for _, raw := range lu.subtables {
		kind := lu.lookupType
		data := raw
		if kind == 9 {
			var ok bool
			kind, data, ok = unwrapOTExtension(raw)
			if !ok {
				continue
			}
		}
		st, ok := prepareGPOSSubtable(kind, data)
		if !ok {
			continue
		}
		out = append(out, st)
	}
	return out
}

func prepareGPOSSubtable(kind uint16, data []byte) (otSubtable, bool) {
	switch kind {
	case 1:
		cov, ok := coverageAt(data, 6)
		if !ok {
			return otSubtable{}, false
		}
		return otSubtable{lookupType: 1, data: data, cov: cov}, true
	case 2:
		return preparePairPos(data)
	default:
		return otSubtable{}, false
	}
}

func preparePairPos(data []byte) (otSubtable, bool) {
	if len(data) < 2 {
		return otSubtable{}, false
	}
	switch binary.BigEndian.Uint16(data[0:2]) {
	case 1:
		if len(data) < 10 {
			return otSubtable{}, false
		}
		pairSetCount := int(binary.BigEndian.Uint16(data[8:10]))
		if len(data) < 10+pairSetCount*2 {
			return otSubtable{}, false
		}
		cov, ok := coverageAt(data, 10)
		if !ok {
			return otSubtable{}, false
		}
		return otSubtable{lookupType: 2, data: data, cov: cov}, true
	case 2:
		if len(data) < 16 {
			return otSubtable{}, false
		}
		covOff := int(binary.BigEndian.Uint16(data[2:4]))
		classDef1Off := int(binary.BigEndian.Uint16(data[8:10]))
		classDef2Off := int(binary.BigEndian.Uint16(data[10:12]))
		if covOff >= len(data) || classDef1Off >= len(data) || classDef2Off >= len(data) {
			return otSubtable{}, false
		}
		cov := parseCoverage(data[covOff:])
		class1 := parseClassDef(data[classDef1Off:])
		class2 := parseClassDef(data[classDef2Off:])
		if cov == nil || class1 == nil || class2 == nil {
			return otSubtable{}, false
		}
		return otSubtable{lookupType: 2, data: data, cov: cov, class1: class1, class2: class2}, true
	default:
		return otSubtable{}, false
	}
}

// coverageAt parses the Coverage table whose Offset16 is at data[2:4].
// minLen is the smallest header that must be present before that offset is used.
func coverageAt(data []byte, minLen int) (otCoverage, bool) {
	if len(data) < minLen {
		return nil, false
	}
	covOff := int(binary.BigEndian.Uint16(data[2:4]))
	if covOff >= len(data) {
		return nil, false
	}
	cov := parseCoverage(data[covOff:])
	if cov == nil {
		return nil, false
	}
	return cov, true
}

// gposAdjustment holds the positioning adjustments for a glyph.
type gposAdjustment struct {
	xPlacement int16
	yPlacement int16
	xAdvance   int16
	yAdvance   int16
}

// applyGPOS applies GPOS positioning to a glyph buffer.
// Returns per-glyph adjustments in font units.
func (g *gposTable) applyGPOS(
	glyphs []shapingGlyph,
	scriptTag, langTag [4]byte,
	desiredTags [][4]byte,
) []gposAdjustment {
	adjustments := make([]gposAdjustment, len(glyphs))

	lookupIndices := collectLookupIndices(g.scripts, g.features, scriptTag, langTag, desiredTags)
	for _, li := range lookupIndices {
		if int(li) >= len(g.lookups) {
			continue
		}
		g.applyLookup(&g.lookups[li], glyphs, adjustments)
	}
	return adjustments
}

// applyLookup applies a single GPOS lookup.
// Extension positioning (Type 9) is resolved when the lookup is prepared.
func (g *gposTable) applyLookup(lu *otLookup, glyphs []shapingGlyph, adj []gposAdjustment) {
	for i := range lu.ready {
		applyPreparedPos(&lu.ready[i], glyphs, adj)
	}
}

func applyPreparedPos(st *otSubtable, glyphs []shapingGlyph, adj []gposAdjustment) {
	switch st.lookupType {
	case 1:
		applySinglePos(st.data, st.cov, glyphs, adj)
	case 2:
		applyPairPos(st, glyphs, adj)
	default:
		// Types 3-8 (cursive, mark-to-base, mark-to-ligature, mark-to-mark,
		// context, chaining context) not yet implemented.
	}
}

// --- Lookup Type 1: Single Adjustment ---

// applySinglePos applies single glyph position adjustment.
func applySinglePos(data []byte, cov otCoverage, glyphs []shapingGlyph, adj []gposAdjustment) {
	if len(data) < 6 || cov == nil {
		return
	}
	format := binary.BigEndian.Uint16(data[0:2])
	valueFormat := binary.BigEndian.Uint16(data[4:6])

	switch format {
	case 1:
		// Format 1: same ValueRecord for all covered glyphs.
		vr, _ := parseValueRecord(data, 6, valueFormat)
		for i := range glyphs {
			if _, ok := cov.contains(glyphs[i].gid); ok {
				adj[i].xPlacement += vr.xPlacement
				adj[i].yPlacement += vr.yPlacement
				adj[i].xAdvance += vr.xAdvance
				adj[i].yAdvance += vr.yAdvance
			}
		}
	case 2:
		// Format 2: array of ValueRecords, one per covered glyph. The value
		// count at data[6:8] needs at least 8 bytes in the subtable.
		if len(data) < 8 {
			return
		}
		vrSize := valueRecordSize(valueFormat)
		valCount := int(binary.BigEndian.Uint16(data[6:8]))
		for i := range glyphs {
			idx, ok := cov.contains(glyphs[i].gid)
			if !ok || idx >= valCount {
				continue
			}
			vr, _ := parseValueRecord(data, 8+idx*vrSize, valueFormat)
			adj[i].xPlacement += vr.xPlacement
			adj[i].yPlacement += vr.yPlacement
			adj[i].xAdvance += vr.xAdvance
			adj[i].yAdvance += vr.yAdvance
		}
	}
}

// --- Lookup Type 2: Pair Adjustment (Kerning) ---

// applyPairPos applies pair positioning (kerning) to adjacent glyph pairs.
func applyPairPos(st *otSubtable, glyphs []shapingGlyph, adj []gposAdjustment) {
	data := st.data
	if len(data) < 2 || st.cov == nil {
		return
	}
	switch binary.BigEndian.Uint16(data[0:2]) {
	case 1:
		applyPairPosFormat1(data, st.cov, glyphs, adj)
	case 2:
		applyPairPosFormat2(data, st, glyphs, adj)
	}
}

// applyPairPosFormat1 applies pair adjustment using specific glyph pairs.
func applyPairPosFormat1(data []byte, cov otCoverage, glyphs []shapingGlyph, adj []gposAdjustment) {
	if len(data) < 10 || cov == nil {
		return
	}
	valueFormat1 := binary.BigEndian.Uint16(data[4:6])
	valueFormat2 := binary.BigEndian.Uint16(data[6:8])
	pairSetCount := int(binary.BigEndian.Uint16(data[8:10]))
	if len(data) < 10+pairSetCount*2 {
		return
	}
	vr1Size := valueRecordSize(valueFormat1)
	vr2Size := valueRecordSize(valueFormat2)

	for i := 0; i+1 < len(glyphs); i++ {
		idx, ok := cov.contains(glyphs[i].gid)
		if !ok || idx >= pairSetCount {
			continue
		}
		psOffset := int(binary.BigEndian.Uint16(data[10+idx*2 : 10+idx*2+2]))
		if psOffset >= len(data) {
			continue
		}
		ps := data[psOffset:]
		if len(ps) < 2 {
			continue
		}
		pairValueCount := int(binary.BigEndian.Uint16(ps[0:2]))
		recordSize := 2 + vr1Size + vr2Size // uint16 secondGlyph + vr1 + vr2

		secondGID := glyphs[i+1].gid
		// Binary search for secondGlyph in the PairSet.
		found := searchPairSet(ps[2:], pairValueCount, recordSize, secondGID)
		if found < 0 {
			continue
		}
		recordOff := 2 + found*recordSize

		// Parse value records.
		vr1, n1 := parseValueRecord(ps, recordOff+2, valueFormat1)
		adj[i].xPlacement += vr1.xPlacement
		adj[i].yPlacement += vr1.yPlacement
		adj[i].xAdvance += vr1.xAdvance
		adj[i].yAdvance += vr1.yAdvance

		if valueFormat2 != 0 {
			vr2, _ := parseValueRecord(ps, recordOff+2+n1, valueFormat2)
			adj[i+1].xPlacement += vr2.xPlacement
			adj[i+1].yPlacement += vr2.yPlacement
			adj[i+1].xAdvance += vr2.xAdvance
			adj[i+1].yAdvance += vr2.yAdvance
		}
	}
}

// searchPairSet binary-searches for secondGlyph in a PairSet's PairValueRecords.
// The records start at data[0] and each is recordSize bytes. The secondGlyph
// is the first uint16 in each record.
func searchPairSet(data []byte, count, recordSize int, secondGlyph uint16) int {
	lo, hi := 0, count-1
	for lo <= hi {
		mid := (lo + hi) / 2
		off := mid * recordSize
		if off+2 > len(data) {
			return -1
		}
		gid := binary.BigEndian.Uint16(data[off : off+2])
		if gid == secondGlyph {
			return mid
		}
		if gid < secondGlyph {
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return -1
}

// applyPairPosFormat2 applies pair adjustment using glyph class pairs.
func applyPairPosFormat2(data []byte, st *otSubtable, glyphs []shapingGlyph, adj []gposAdjustment) {
	if len(data) < 16 || st.cov == nil || st.class1 == nil || st.class2 == nil {
		return
	}
	cov := st.cov
	cd1 := st.class1
	cd2 := st.class2
	valueFormat1 := binary.BigEndian.Uint16(data[4:6])
	valueFormat2 := binary.BigEndian.Uint16(data[6:8])
	class1Count := int(binary.BigEndian.Uint16(data[12:14]))
	class2Count := int(binary.BigEndian.Uint16(data[14:16]))

	vr1Size := valueRecordSize(valueFormat1)
	vr2Size := valueRecordSize(valueFormat2)
	recordSize := vr1Size + vr2Size
	arrayStart := 16

	for i := 0; i+1 < len(glyphs); i++ {
		if _, ok := cov.contains(glyphs[i].gid); !ok {
			continue
		}
		c1 := int(cd1.classOf(glyphs[i].gid))
		c2 := int(cd2.classOf(glyphs[i+1].gid))
		if c1 >= class1Count || c2 >= class2Count {
			continue
		}

		recordIndex := c1*class2Count + c2
		recordOff := arrayStart + recordIndex*recordSize

		vr1, n1 := parseValueRecord(data, recordOff, valueFormat1)
		adj[i].xPlacement += vr1.xPlacement
		adj[i].yPlacement += vr1.yPlacement
		adj[i].xAdvance += vr1.xAdvance
		adj[i].yAdvance += vr1.yAdvance

		if valueFormat2 != 0 {
			vr2, _ := parseValueRecord(data, recordOff+n1, valueFormat2)
			adj[i+1].xPlacement += vr2.xPlacement
			adj[i+1].yPlacement += vr2.yPlacement
			adj[i+1].xAdvance += vr2.xAdvance
			adj[i+1].yAdvance += vr2.yAdvance
		}
	}
}
