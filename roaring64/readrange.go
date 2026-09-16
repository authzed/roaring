package roaring64

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/authzed/roaring/v2"
)

// ReadFromRange deserializes the bitmap in data the way ReadFrom does, except
// that it materializes ONLY the values in [rangeStart, rangeEnd). It returns
// the number of bytes of data the whole serialized bitmap occupies -- the same
// count ReadFrom would return, as an int rather than ReadFrom's io-style int64
// because it is an offset into the caller's slice and is used as one -- so a
// caller parsing a larger structure that embeds this bitmap can find whatever
// follows it.
//
// It is semantically identical to
//
//	rb.ReadFrom(bytes.NewReader(data))
//	rb = rb.CloneRange(rangeStart, rangeEnd)
//
// but it never allocates the part it is about to discard. The 64-bit format is
// an 8-byte top-level count followed, per entry, by a 4-byte little-endian high
// key and a complete serialized 32-bit bitmap; a roaring64 high key is
// value>>32, so an entry's key alone decides whether ANY of its values can fall
// in the range. For an entry that cannot, the 32-bit payload is stepped over by
// byte offset (roaring.PeekSerializedSize) without decoding a container. Parse-
// then-restrict, by contrast, allocates and copies every container in the whole
// bitmap -- an ~8KB memcpy apiece for bitmap containers -- before dropping most
// of them.
//
// This matters when the wanted window is a small part of a wide bitmap --
// for example, a serialized bitmap that interleaves many logical key spaces
// in its upper bits, of which a given read wants exactly one.
//
// The result never aliases data. Kept entries are decoded through an io.Reader,
// which is the copying path (internal.ByteInputAdapter allocates its own
// buffers, unlike the byte-slice path FromUnsafeBytes/FromBuffer take), so
// data may be reused or invalidated the moment this returns. That is the
// difference between this and a zero-copy view, and it is the whole reason
// this is usable on a buffer whose lifetime ends with the enclosing read
// (for example, a database iterator's value slice).
//
// Bounds are handled exactly as CloneRange handles them, including when they
// do not fall on top-level boundaries: the at most two entries that straddle a
// bound are decoded and then trimmed with the 32-bit RemoveRange, and an entry
// that trims down to nothing is omitted rather than left in the result as an
// empty container. An empty range (rangeStart >= rangeEnd) yields an empty
// bitmap, and still returns the full serialized length.
func (rb *Bitmap) ReadFromRange(data []byte, rangeStart, rangeEnd uint64) (int, error) {
	if len(data) < 8 {
		return len(data), io.ErrUnexpectedEOF
	}
	size := binary.LittleEndian.Uint64(data)
	pos := 8

	rb.highlowcontainer.resize(0)

	// The last INCLUDED value, so that an exclusive rangeEnd landing exactly on
	// a top-level boundary does not select the entry above it. Mirrors
	// CloneRange.
	empty := rangeStart >= rangeEnd
	var hbStart, hbLast, lbStart, lbLast uint32
	if !empty {
		hbStart, lbStart = highbits(rangeStart), lowbits(rangeStart)
		hbLast, lbLast = highbits(rangeEnd-1), lowbits(rangeEnd-1)
	}

	for i := uint64(0); i < size; i++ {
		if len(data)-pos < 4 {
			return pos, fmt.Errorf("error in bitmap.ReadFromRange: could not read key #%d: %w", i, io.ErrUnexpectedEOF)
		}
		key := binary.LittleEndian.Uint32(data[pos:])
		pos += 4

		n, err := roaring.PeekSerializedSize(data[pos:])
		if err != nil {
			return pos, fmt.Errorf("error in bitmap.ReadFromRange: could not size bitmap for key #%d: %w", i, err)
		}

		if !empty && key >= hbStart && key <= hbLast {
			c := roaring.NewBitmap()
			if _, err := c.ReadFrom(bytes.NewReader(data[pos : pos+n])); err != nil {
				return pos, fmt.Errorf("error in bitmap.ReadFromRange: could not deserialize bitmap for key #%d: %w", i, err)
			}
			if key == hbStart && lbStart != 0 {
				c.RemoveRange(0, uint64(lbStart))
			}
			if key == hbLast && lbLast != maxLowBit {
				c.RemoveRange(uint64(lbLast)+1, uint64(maxLowBit)+1)
			}
			if !c.IsEmpty() {
				rb.highlowcontainer.appendContainer(key, c, false)
			}
		}

		pos += n
	}

	return pos, nil
}
