package roaring

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrPeekBadCookie is returned by PeekSerializedSize when the header at the
// head of the supplied bytes is not a serialized roaring bitmap at all.
var ErrPeekBadCookie = errors.New("roaring: did not find expected serialCookie in header")

// PeekSerializedSize returns the number of bytes that the serialized bitmap at
// the head of data occupies, which is exactly what ReadFrom would consume from
// it -- WITHOUT decoding, allocating or even reading a single container body.
//
// It exists so that a caller walking a concatenation of serialized bitmaps
// (roaring64's top-level format is exactly that: an 8-byte count, then a
// 4-byte high key followed by a whole serialized 32-bit bitmap, repeated) can
// step over the ones it does not want. Decoding a bitmap only to throw it away
// costs an allocation and an 8KB memcpy per bitmap container in it; stepping
// over it costs one 4-byte read per container and no allocation at all.
//
// The size is derived from the same header fields the decoder itself uses
// (roaringArray.readFrom), and deliberately NOT from the optional offset
// header, even though the last offset plus the last container's length would
// give the answer in O(1) rather than O(containers). The offset header is
// redundant data that the decoder never validates and never reads for content
// -- it is skipped wholesale -- so a bitmap with a corrupt or non-conforming
// offset header still decodes correctly today. Sizing from it would make such
// a bitmap silently mis-skip instead, i.e. hand the caller the middle of some
// other bitmap and call it a header. Sizing from the cardinalities means this
// function agrees with the decoder by construction: both walk the same
// per-container lengths in the same order, and if one is wrong they are wrong
// together and loudly.
//
// The lengths are, per container and matching writeTo exactly:
//
//   - run container (its bit set in the is-run bitmap): a uint16 run count
//     followed by that many 4-byte intervals, so 2 + 4*runs. The run count is
//     the only per-container datum that is not in the header, so those two
//     bytes are read; nothing else in the body is.
//   - bitmap container (cardinality > arrayDefaultMaxSize): always
//     arrayDefaultMaxSize*2 == 8192 bytes, a fixed 1024-uint64 word array
//     regardless of cardinality.
//   - array container: 2 bytes per element, so 2*cardinality.
//
// Every field is bounds-checked against data before it is read, so a truncated
// or malformed input yields io.ErrUnexpectedEOF (or ErrPeekBadCookie) rather
// than a panic or a plausible-looking wrong length.
func PeekSerializedSize(data []byte) (int, error) {
	if len(data) < 4 {
		return 0, io.ErrUnexpectedEOF
	}
	cookie := binary.LittleEndian.Uint32(data)
	pos := 4

	var size int
	var isRunBitmap []byte
	switch {
	case cookie&0x0000FFFF == serialCookie:
		// The run-container cookie packs (size-1) into its high 16 bits and is
		// followed by a bit per container saying which are run containers.
		size = int(cookie>>16) + 1
		isRunBitmapSize := (size + 7) / 8
		if len(data)-pos < isRunBitmapSize {
			return 0, io.ErrUnexpectedEOF
		}
		isRunBitmap = data[pos : pos+isRunBitmapSize]
		pos += isRunBitmapSize
	case cookie == serialCookieNoRunContainer:
		if len(data)-pos < 4 {
			return 0, io.ErrUnexpectedEOF
		}
		size = int(binary.LittleEndian.Uint32(data[pos:]))
		pos += 4
	default:
		return 0, fmt.Errorf("%w: %d", ErrPeekBadCookie, cookie)
	}

	if size > (1 << 16) {
		return 0, errors.New("roaring: it is logically impossible to have more than (1<<16) containers")
	}

	// Descriptive header: one (key, cardinality-1) uint16 pair per container.
	if len(data)-pos < 4*size {
		return 0, io.ErrUnexpectedEOF
	}
	keycard := data[pos : pos+4*size]
	pos += 4 * size

	// Offset header, present under exactly the condition writeTo writes it
	// under and readFrom skips it under.
	if isRunBitmap == nil || size >= noOffsetThreshold {
		if len(data)-pos < 4*size {
			return 0, io.ErrUnexpectedEOF
		}
		pos += 4 * size
	}

	for i := 0; i < size; i++ {
		card := int(binary.LittleEndian.Uint16(keycard[4*i+2:])) + 1

		var n int
		switch {
		case isRunBitmap != nil && isRunBitmap[i/8]&(1<<(uint(i)%8)) != 0:
			if len(data)-pos < 2 {
				return 0, io.ErrUnexpectedEOF
			}
			n = 2 + int(binary.LittleEndian.Uint16(data[pos:]))*4
		case card > arrayDefaultMaxSize:
			n = arrayDefaultMaxSize * 2
		default:
			n = card * 2
		}

		if len(data)-pos < n {
			return 0, io.ErrUnexpectedEOF
		}
		pos += n
	}

	return pos, nil
}
