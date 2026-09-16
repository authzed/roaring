package roaring64

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubtractHighKeyOffset(t *testing.T) {
	t.Parallel()

	const delta = uint32(3)
	base := uint64(delta) << 32

	src := New()
	for _, v := range []uint64{base, base + 1, base + 70000, base + (1 << 20)} {
		src.Add(v)
	}

	got, err := src.SubtractHighKeyOffset(delta)
	require.NoError(t, err)

	want := New()
	for _, v := range []uint64{0, 1, 70000, 1 << 20} {
		want.Add(v)
	}
	require.True(t, want.Equals(got))

	// Serialized output must be identical to a bitmap built directly, or the
	// optimization would change the bytes shipped to the customer.
	gotBytes, err := got.ToBytes()
	require.NoError(t, err)
	wantBytes, err := want.ToBytes()
	require.NoError(t, err)
	require.Equal(t, wantBytes, gotBytes)
}

func TestSubtractHighKeyOffsetRejectsUnderflow(t *testing.T) {
	t.Parallel()

	src := New()
	src.Add(5) // high key 0
	_, err := src.SubtractHighKeyOffset(1)
	require.Error(t, err, "a value below the offset must fail rather than wrap")
}

// TestSubtractHighKeyOffsetMultipleHighKeys is the multi-key shape: a
// partition can span up to 4096 top-level (high-key) entries, since the
// object ID's top 12 bits vary across the partition. A single-high-key test
// exercises the loop body exactly once and cannot catch a bug in key
// reassembly, ordering, or byte-identity across entries -- this test spans
// three high keys, with several low-bits values in each, to prove those
// properties hold across entries and not just within one.
func TestSubtractHighKeyOffsetMultipleHighKeys(t *testing.T) {
	t.Parallel()

	const delta = uint32(3)
	base := uint64(delta) << 32

	srcVals := []uint64{
		base, base + 1, base + 70000, base + (1 << 20), // high key delta+0
		base + (1 << 32), base + (1 << 32) + 5, base + (1 << 32) + 70001, // high key delta+1
		base + (2 << 32) + 12345, base + (2 << 32) + 999999, // high key delta+2
	}
	src := New()
	for _, v := range srcVals {
		src.Add(v)
	}

	got, err := src.SubtractHighKeyOffset(delta)
	require.NoError(t, err)

	wantVals := []uint64{
		0, 1, 70000, 1 << 20,
		1 << 32, (1 << 32) + 5, (1 << 32) + 70001,
		(2 << 32) + 12345, (2 << 32) + 999999,
	}
	want := New()
	for _, v := range wantVals {
		want.Add(v)
	}

	require.True(t, want.Equals(got))
	// Ordering preserved across entries: constant-subtracted-from-sorted-keys
	// stays sorted, so this should already follow from Equals, but assert it
	// directly since it's exactly the property a reassembly bug would break.
	require.Equal(t, want.ToArray(), got.ToArray())

	// Serialized output must be identical to a bitmap built directly, or the
	// optimization would change the bytes shipped to the customer -- and a
	// multi-entry bitmap is exactly where a key-reassembly bug would surface
	// as a byte difference that a single-entry test could not catch.
	gotBytes, err := got.ToBytes()
	require.NoError(t, err)
	wantBytes, err := want.ToBytes()
	require.NoError(t, err)
	require.Equal(t, wantBytes, gotBytes)
}

// TestSubtractHighKeyOffsetZeroDeltaIsIdentity checks the delta == 0
// boundary: every key already satisfies key >= delta trivially, so the
// result must be byte-identical to the source rather than merely
// value-equal.
func TestSubtractHighKeyOffsetZeroDeltaIsIdentity(t *testing.T) {
	t.Parallel()

	src := New()
	for _, v := range []uint64{0, 1, 1 << 32, (1 << 32) + 5, (3 << 33) + 42} {
		src.Add(v)
	}

	got, err := src.SubtractHighKeyOffset(0)
	require.NoError(t, err)
	require.True(t, src.Equals(got))

	srcBytes, err := src.ToBytes()
	require.NoError(t, err)
	gotBytes, err := got.ToBytes()
	require.NoError(t, err)
	require.Equal(t, srcBytes, gotBytes)
}

// TestSubtractHighKeyOffsetFailsEvenWhenValidKeysArePresent guards against a
// partial result. A roaring64 bitmap always stores its top-level keys in
// ascending order, so an invalid (< delta) key can never be positioned after
// a valid one -- the smallest key is always checked first, which is exactly
// why fail-fast is exhaustive rather than a first-key coincidence. What that
// invariant does NOT prove on its own is that this implementation actually
// aborts the whole call instead of silently skipping the one bad entry and
// returning a bitmap built from only the valid, larger keys. This test has
// valid keys (5, 10) alongside an invalid one (1) and asserts the call fails
// outright.
func TestSubtractHighKeyOffsetFailsEvenWhenValidKeysArePresent(t *testing.T) {
	t.Parallel()

	const delta = uint32(3)
	src := New()
	src.Add(uint64(1) << 32)          // high key 1: below delta, invalid
	src.Add((uint64(5) << 32) + 42)   // high key 5: valid
	src.Add((uint64(10) << 32) + 999) // high key 10: valid

	_, err := src.SubtractHighKeyOffset(delta)
	require.Error(t, err, "an invalid key must fail the whole call even when later keys are valid")
}

// subtractHighKeyOffsetLayouts are the top-level (high-key) layouts the two
// forms must agree on. The single-key case is the one a 2^32-aligned
// partition lookup actually hits, and is also the weakest possible test: it
// runs the key loop exactly once, so it cannot catch an ordering bug, a
// per-key arithmetic bug, or a container/key misalignment. The multi-key
// cases are what make the agreement meaningful.
var subtractHighKeyOffsetLayouts = []struct {
	name  string
	delta uint32
	vals  []uint64
}{
	{
		// The mirrored-partition shape: one high key, many values under it.
		name:  "single high key",
		delta: 3,
		vals:  []uint64{3 << 32, (3 << 32) + 1, (3 << 32) + 70000, (3 << 32) + (1 << 20)},
	},
	{
		name:  "adjacent high keys",
		delta: 3,
		vals: []uint64{
			3 << 32, (3 << 32) + 9,
			4 << 32, (4 << 32) + 70001,
			5 << 32, (5 << 32) + 999999,
		},
	},
	{
		// Sparse keys, so a bug that assumed contiguity would show up.
		name:  "sparse high keys",
		delta: 7,
		vals: []uint64{
			(7 << 32) + 1,
			(1000 << 32) + 2,
			(4095 << 32) + 3,
			(1 << 31 << 32) + 4,
		},
	},
	{
		// delta == 0 must be an exact identity, not merely value-equal.
		name:  "zero delta",
		delta: 0,
		vals:  []uint64{0, 1, 1 << 32, (1 << 32) + 5, (3 << 33) + 42},
	},
	{
		// The key equal to delta is the boundary the underflow check straddles.
		name:  "key exactly equal to delta",
		delta: 12,
		vals:  []uint64{12 << 32, (12 << 32) + 77, (13 << 32) + 88},
	},
	{
		name:  "empty bitmap",
		delta: 5,
		vals:  nil,
	},
	{
		// Dense enough under one key to occupy a bitmap container rather than
		// an array container, so the two forms are compared on a container
		// type whose Clone path differs.
		name:  "dense single high key",
		delta: 2,
		vals:  nil, // filled in by the test
	},
}

// TestSubtractHighKeyOffsetInPlaceMatchesAllocating is the load-bearing test
// for the in-place form: for every high-key layout, mutating a bitmap in
// place must produce exactly what the allocating form returns -- same values,
// same top-level structure, and byte-identical serialization, since the
// serialized bytes are what a caller actually ships.
func TestSubtractHighKeyOffsetInPlaceMatchesAllocating(t *testing.T) {
	t.Parallel()

	for _, tc := range subtractHighKeyOffsetLayouts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			vals := tc.vals
			if tc.name == "dense single high key" {
				for v := uint64(0); v < 40000; v++ {
					vals = append(vals, (2<<32)+v*2)
				}
			}

			src := New()
			for _, v := range vals {
				src.Add(v)
			}

			allocating, err := src.SubtractHighKeyOffset(tc.delta)
			require.NoError(t, err)

			inPlace := New()
			for _, v := range vals {
				inPlace.Add(v)
			}
			require.NoError(t, inPlace.SubtractHighKeyOffsetInPlace(tc.delta))

			require.Equal(t, allocating.GetCardinality(), inPlace.GetCardinality())
			require.True(t, allocating.Equals(inPlace), "in-place result differs from allocating result")
			require.Equal(t, allocating.ToArray(), inPlace.ToArray())

			// The structural invariant the in-place rewrite could break: keys
			// must still be ascending, and still line up with their containers.
			require.NoError(t, inPlace.highlowcontainer.validate())
			require.Equal(t, allocating.highlowcontainer.keys, inPlace.highlowcontainer.keys)

			allocBytes, err := allocating.ToBytes()
			require.NoError(t, err)
			inPlaceBytes, err := inPlace.ToBytes()
			require.NoError(t, err)
			require.Equal(t, allocBytes, inPlaceBytes)

			// The source the allocating form was given must be untouched by it,
			// which is the difference between the two forms.
			require.Equal(t, uint64(len(vals)), src.GetCardinality())
		})
	}
}

// TestSubtractHighKeyOffsetInPlaceRejectsUnderflow pins the two properties the
// underflow check has to have: it fails rather than wrapping, and -- unlike a
// naive single-pass rewrite -- it leaves the receiver exactly as it found it,
// so a rejected call cannot hand back a half-shifted bitmap.
func TestSubtractHighKeyOffsetInPlaceRejectsUnderflow(t *testing.T) {
	t.Parallel()

	t.Run("single key below delta", func(t *testing.T) {
		t.Parallel()

		src := New()
		src.Add(5) // high key 0
		require.Error(t, src.SubtractHighKeyOffsetInPlace(1),
			"a value below the offset must fail rather than wrap")
		require.True(t, src.Contains(5), "a rejected call must leave the receiver unmodified")
	})

	t.Run("valid keys present alongside an invalid one", func(t *testing.T) {
		t.Parallel()

		const delta = uint32(3)
		vals := []uint64{
			1 << 32,          // high key 1: below delta, invalid
			(5 << 32) + 42,   // valid
			(10 << 32) + 999, // valid
		}
		src := New()
		for _, v := range vals {
			src.Add(v)
		}

		require.Error(t, src.SubtractHighKeyOffsetInPlace(delta),
			"an invalid key must fail the whole call even when later keys are valid")

		// Nothing shifted: a partial rewrite here would have left keys 5 and 10
		// as 2 and 7 while key 1 stayed put, which is both wrong and still
		// ascending -- i.e. silently corrupt rather than detectably broken.
		require.Equal(t, vals, src.ToArray())
		require.NoError(t, src.highlowcontainer.validate())
	})
}
