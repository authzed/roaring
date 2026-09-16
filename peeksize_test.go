package roaring

import (
	"bytes"
	"io"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// peekSizeFixtures covers every container type, both cookies, and both sides
// of noOffsetThreshold -- the four header shapes PeekSerializedSize has to get
// right.
func peekSizeFixtures() map[string]*Bitmap {
	fixtures := map[string]*Bitmap{}

	fixtures["empty"] = New()
	fixtures["single value"] = BitmapOf(7)

	// Array containers only (cardinality <= arrayDefaultMaxSize each).
	arrays := New()
	for k := uint32(0); k < 6; k++ {
		for i := uint32(0); i < 1000; i++ {
			arrays.Add(k<<16 | (i * 61))
		}
	}
	fixtures["array containers"] = arrays

	// Bitmap containers (cardinality > arrayDefaultMaxSize), which serialize to
	// a fixed 8192 bytes regardless of cardinality.
	bitmaps := New()
	for k := uint32(0); k < 4; k++ {
		for i := uint32(0); i < 20000; i++ {
			bitmaps.Add(k<<16 | (i * 3))
		}
	}
	fixtures["bitmap containers"] = bitmaps

	// A full container: cardinality 65536, i.e. the descriptive header's
	// cardinality-1 field at its maximum.
	full := New()
	full.AddRange(0, 1<<16)
	fixtures["full container"] = full

	// Run containers, above noOffsetThreshold containers so the offset header
	// is still written.
	manyRuns := New()
	for k := uint32(0); k < 8; k++ {
		manyRuns.AddRange(uint64(k)<<16, uint64(k)<<16+40000)
	}
	manyRuns.RunOptimize()
	fixtures["run containers with offsets"] = manyRuns

	// Run containers, BELOW noOffsetThreshold containers, which is the one
	// shape where the offset header is omitted.
	fewRuns := New()
	fewRuns.AddRange(0, 40000)
	fewRuns.AddRange(1<<16, 1<<16+40000)
	fewRuns.RunOptimize()
	fixtures["run containers without offsets"] = fewRuns

	// Mixed: run, array and bitmap containers in one bitmap, so the is-run
	// bitmap actually discriminates rather than being all-ones.
	mixed := New()
	mixed.AddRange(0, 40000)           // run after RunOptimize
	for i := uint32(0); i < 500; i++ { // array
		mixed.Add(1<<16 | (i * 101))
	}
	for i := uint32(0); i < 20000; i++ { // bitmap
		mixed.Add(2<<16 | (i * 3))
	}
	mixed.RunOptimize()
	fixtures["mixed containers"] = mixed

	// Random, as a shape nobody designed.
	random := New()
	// nolint:gosec
	r := rand.New(rand.NewSource(0xC0FFEE))
	for i := 0; i < 30000; i++ {
		random.Add(uint32(r.Int31n(1 << 22)))
	}
	fixtures["random"] = random

	return fixtures
}

// TestPeekSerializedSizeMatchesActualLength is the correctness argument:
// whatever PeekSerializedSize says must be exactly what the writer wrote and
// exactly what the reader consumes. Anything else means a caller stepping over
// a bitmap lands in the middle of it.
func TestPeekSerializedSizeMatchesActualLength(t *testing.T) {
	for name, bm := range peekSizeFixtures() {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		got, err := PeekSerializedSize(data)
		require.NoError(t, err, name)
		assert.Equalf(t, len(data), got, "%s: peeked size disagrees with serialized length", name)
		assert.Equalf(t, int(bm.GetSerializedSizeInBytes()), got, "%s: peeked size disagrees with GetSerializedSizeInBytes", name)

		// And what the decoder actually consumes, which is the property the
		// skip depends on.
		var out Bitmap
		n, err := out.ReadFrom(bytes.NewReader(data))
		require.NoError(t, err, name)
		assert.Equalf(t, int64(got), n, "%s: peeked size disagrees with ReadFrom's consumption", name)
		assert.Truef(t, bm.Equals(&out), "%s: round trip changed the bitmap", name)
	}
}

// TestPeekSerializedSizeIgnoresTrailingBytes pins that the size is derived from
// the header rather than from the length of the buffer: the byte-offset skip is
// only useful on a buffer that holds more than the one bitmap.
func TestPeekSerializedSizeIgnoresTrailingBytes(t *testing.T) {
	for name, bm := range peekSizeFixtures() {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		padded := append(append([]byte{}, data...), []byte("trailing garbage, quite a lot of it")...)
		got, err := PeekSerializedSize(padded)
		require.NoError(t, err, name)
		assert.Equalf(t, len(data), got, "%s: trailing bytes changed the peeked size", name)
	}
}

// TestPeekSerializedSizeTruncated pins that every field is bounds-checked:
// truncating anywhere must report an error, never a plausible wrong length and
// never a panic.
func TestPeekSerializedSizeTruncated(t *testing.T) {
	for name, bm := range peekSizeFixtures() {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		for cut := 0; cut < len(data); cut++ {
			_, err := PeekSerializedSize(data[:cut])
			assert.Errorf(t, err, "%s: truncation to %d bytes was accepted", name, cut)
		}
	}
}

// TestPeekSerializedSizeBadCookie pins the one input that is not a truncation:
// bytes that are not a serialized bitmap at all.
func TestPeekSerializedSizeBadCookie(t *testing.T) {
	_, err := PeekSerializedSize([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	assert.ErrorIs(t, err, ErrPeekBadCookie)

	_, err = PeekSerializedSize(nil)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
}
