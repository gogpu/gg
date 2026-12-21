// Malformed CBLC/CBDT regression tests for parser bounds panics (P2-FONT-013, F5).
package emoji

import (
	"encoding/binary"
	"errors"
	"testing"
)

func TestCBDTExtractor_ExtractImageDataOffsetWrap(t *testing.T) {
	e := &CBDTExtractor{cbdtData: make([]byte, 32)}
	// offset + size wraps in uint32 to 8, while the real range
	// 0xFFFFFFF8..0x100000008 lies outside the table.
	_, err := e.extractImageData(1, 0xFFFFFFF8, 16, imageFormat17, nil, nil)
	if !errors.Is(err, ErrInvalidCBDTData) {
		t.Fatalf("extractImageData error = %v, want ErrInvalidCBDTData", err)
	}
}

func TestCBDTExtractor_ParseIndexSubtableInvertedRange(t *testing.T) {
	// IndexSubHeader at offset 8: indexFormat 1 (variable offsets), imageFormat 17,
	// imageDataOffset 0. firstGlyphIndex 5 > lastGlyphIndex 2 makes numGlyphs
	// negative; the offset array length must be rejected before make.
	data := make([]byte, 24)
	binary.BigEndian.PutUint16(data[8:10], indexFormat1)
	binary.BigEndian.PutUint16(data[10:12], imageFormat17)
	e := &CBDTExtractor{cblcData: data}
	ist := &indexSubtable{firstGlyphIndex: 5, lastGlyphIndex: 2}
	if err := e.parseIndexSubtable(8, ist); !errors.Is(err, ErrInvalidCBLCData) {
		t.Fatalf("parseIndexSubtable error = %v, want ErrInvalidCBLCData", err)
	}
}
