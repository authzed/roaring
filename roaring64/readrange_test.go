package roaring64

import (
	"bytes"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadFromRangeMatchesParseThenRestrict is the correctness argument:
// ReadFromRange must be indistinguishable from the parse-everything-then-cut
// sequence it replaces, for every fixture and every window -- including the
// unaligned and empty ones, which is where a container-boundary shortcut would
// go wrong silently.
func TestReadFromRangeMatchesParseThenRestrict(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		for _, w := range cloneRangeWindows() {
			var got Bitmap
			n, err := got.ReadFromRange(data, w[0], w[1])
			require.NoErrorf(t, err, "%s [%d,%d)", name, w[0], w[1])
			assert.Equalf(t, len(data), n, "%s [%d,%d): consumed length", name, w[0], w[1])

			var full Bitmap
			_, err = full.ReadFrom(bytes.NewReader(data))
			require.NoErrorf(t, err, "%s", name)
			want := full.CloneRange(w[0], w[1])

			assert.Truef(t, want.Equals(&got),
				"%s [%d,%d): want card %d, got card %d", name, w[0], w[1],
				want.GetCardinality(), got.GetCardinality())

			// Serialized equality too: a value-equal result built from
			// different container types would still change what a caller
			// writes downstream.
			wantBytes, err := want.ToBytes()
			require.NoError(t, err)
			gotBytes, err := got.ToBytes()
			require.NoError(t, err)
			assert.Equalf(t, wantBytes, gotBytes, "%s [%d,%d): serialized forms differ", name, w[0], w[1])
		}
	}
}

// TestReadFromRangeMatchesNaive checks against a per-value filter as well, so
// the test does not merely agree with CloneRange in the way two implementations
// of the same wrong idea would.
func TestReadFromRangeMatchesNaive(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		for _, w := range cloneRangeWindows() {
			var got Bitmap
			_, err := got.ReadFromRange(data, w[0], w[1])
			require.NoErrorf(t, err, "%s [%d,%d)", name, w[0], w[1])

			want := naiveCloneRange(bm, w[0], w[1])
			assert.Truef(t, want.Equals(&got),
				"%s [%d,%d): want card %d, got card %d", name, w[0], w[1],
				want.GetCardinality(), got.GetCardinality())
		}
	}
}

// TestReadFromRangeConsumedLengthMatchesReadFrom pins the return value that
// callers parsing a larger structure depend on: a byte count that is short or
// long by even one puts the next field's parse in the middle of this bitmap.
// Trailing bytes must not change it.
func TestReadFromRangeConsumedLengthMatchesReadFrom(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		var full Bitmap
		wantN64, err := full.ReadFrom(bytes.NewReader(data))
		require.NoError(t, err, name)
		wantN := int(wantN64)

		padded := append(append([]byte{}, data...), 0xFE, 0xFF, 0x01, 0x02, 0x03)
		for _, w := range [][2]uint64{{0, math.MaxUint64}, {0, 0}, {1 << 44, 2 << 44}, {9 << 44, 10 << 44}} {
			var got Bitmap
			gotN, err := got.ReadFromRange(padded, w[0], w[1])
			require.NoErrorf(t, err, "%s [%d,%d)", name, w[0], w[1])
			assert.Equalf(t, wantN, gotN, "%s [%d,%d): consumed length differs from ReadFrom", name, w[0], w[1])
			assert.Equalf(t, len(data), gotN, "%s [%d,%d): consumed length differs from serialized length", name, w[0], w[1])
		}
	}
}

// TestReadFromRangeDoesNotAliasInput is the property that makes this usable on
// a database iterator's value slice: the result must survive the input being
// overwritten. A zero-copy view (FromBuffer/FromUnsafeBytes) would fail this.
func TestReadFromRangeDoesNotAliasInput(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		data, err := bm.ToBytes()
		require.NoError(t, err, name)

		scratch := append([]byte{}, data...)

		var got Bitmap
		_, err = got.ReadFromRange(scratch, 0, math.MaxUint64)
		require.NoError(t, err, name)
		before := got.GetCardinality()
		beforeBytes, err := got.ToBytes()
		require.NoError(t, err, name)

		for i := range scratch {
			scratch[i] = 0xA5
		}

		assert.Equalf(t, before, got.GetCardinality(), "%s: cardinality changed after the input was overwritten", name)
		afterBytes, err := got.ToBytes()
		require.NoError(t, err, name)
		assert.Equalf(t, beforeBytes, afterBytes, "%s: content changed after the input was overwritten", name)
	}
}

// TestReadFromRangeTruncated pins that a truncated buffer errors rather than
// producing a short bitmap: a partially parsed authorization set is a wrong
// answer, not a degraded one.
func TestReadFromRangeTruncated(t *testing.T) {
	bm := New()
	for tn := uint64(1); tn <= 4; tn++ {
		for i := uint64(0); i < 30000; i++ {
			bm.Add(tn<<44 | (i * 7))
		}
	}
	data, err := bm.ToBytes()
	require.NoError(t, err)

	for cut := 0; cut < len(data); cut += 97 {
		var got Bitmap
		_, err := got.ReadFromRange(data[:cut], 1<<44, 2<<44)
		assert.Errorf(t, err, "truncation to %d bytes was accepted", cut)
	}
}

// TestReadFromRangeReusesReceiver pins that a receiver holding a previous parse
// is reset, not appended to -- the same contract ReadFrom has.
func TestReadFromRangeReusesReceiver(t *testing.T) {
	first := BitmapOf(1<<44|1, 1<<44|2, 2<<44|3)
	second := BitmapOf(5<<44|9, 6<<44|10)

	firstData, err := first.ToBytes()
	require.NoError(t, err)
	secondData, err := second.ToBytes()
	require.NoError(t, err)

	var rb Bitmap
	_, err = rb.ReadFromRange(firstData, 0, math.MaxUint64)
	require.NoError(t, err)
	require.Equal(t, uint64(3), rb.GetCardinality())

	_, err = rb.ReadFromRange(secondData, 0, math.MaxUint64)
	require.NoError(t, err)
	assert.True(t, second.Equals(&rb))
}
