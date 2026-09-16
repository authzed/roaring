package roaring64

import (
	"math"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
)

// naiveCloneRange is the ground truth: every value of rb in [start, end),
// one at a time, with no container reasoning at all.
func naiveCloneRange(rb *Bitmap, start, end uint64) *Bitmap {
	out := New()
	it := rb.Iterator()
	for it.HasNext() {
		v := it.Next()
		if v >= start && v < end {
			out.Add(v)
		}
	}
	return out
}

// removeRangeCloneRange is the naive implementation CloneRange replaces:
// clone the whole bitmap, then remove everything outside the window. It cannot
// express an exclusive bound above math.MaxUint64, so the caller strips that
// one value separately -- which is exactly what a clone-then-restrict caller
// does.
func removeRangeCloneRange(rb *Bitmap, start, end uint64) *Bitmap {
	out := rb.Clone()
	out.RemoveRange(0, start)
	out.RemoveRange(end, math.MaxUint64)
	out.Remove(math.MaxUint64)
	return out
}

func cloneRangeFixtures(t *testing.T) map[string]*Bitmap {
	t.Helper()

	fixtures := map[string]*Bitmap{}

	fixtures["empty"] = New()
	fixtures["single"] = BitmapOf(1 << 40)

	// Values spread across several top-level (>>32) keys, dense enough inside
	// each to produce bitmap containers rather than arrays.
	dense := New()
	for hi := uint64(0); hi < 5; hi++ {
		for i := uint64(0); i < 20000; i++ {
			dense.Add(hi<<32 | (i * 3))
		}
	}
	fixtures["dense multi high key"] = dense

	// Sparse: array containers, and gaps between top-level keys.
	sparse := New()
	// nolint:gosec
	r := rand.New(rand.NewSource(0x5EED))
	for i := 0; i < 5000; i++ {
		sparse.Add(uint64(r.Int63n(1 << 45)))
	}
	fixtures["sparse random"] = sparse

	// Runs, so RunOptimize-able containers are covered too.
	runs := New()
	runs.AddRange(1<<32, 1<<32+100000)
	runs.AddRange(3<<32+50, 3<<32+70000)
	runs.RunOptimize()
	fixtures["runs"] = runs

	// A partitioned ID space, with partitions 2^44 apart.
	partitioned := New()
	for tn := uint64(1); tn <= 4; tn++ {
		for i := uint64(0); i < 30000; i++ {
			partitioned.Add(tn<<44 | (i * 7))
		}
	}
	fixtures["partitioned"] = partitioned

	// Values at the very top of the space, so the math.MaxUint64 edge is real.
	top := BitmapOf(math.MaxUint64, math.MaxUint64-1, math.MaxUint64-1000, 1<<63)
	fixtures["top of space"] = top

	return fixtures
}

func cloneRangeWindows() [][2]uint64 {
	const partition = uint64(1) << 44
	return [][2]uint64{
		{0, math.MaxUint64},                     // everything
		{0, 0},                                  // empty
		{100, 50},                               // reversed
		{partition, 2 * partition},              // one aligned partition
		{2 * partition, 3 * partition},          // another
		{1 << 32, 3 << 32},                      // top-level aligned, narrow
		{1<<32 + 12345, 3<<32 - 99},             // BOTH bounds unaligned
		{1<<32 + 1, 1<<32 + 2},                  // one value, inside one entry
		{5 << 32, 6 << 32},                      // a range with nothing in it
		{math.MaxUint64 - 2000, math.MaxUint64}, // the top edge
		{math.MaxUint64, math.MaxUint64},        // degenerate top
		{1<<44 + 7, 1<<44 + 7},                  // degenerate unaligned
		{0, 1 << 44},                            // everything below one partition
		{3 * partition, math.MaxUint64},         // everything above one partition
	}
}

// TestCloneRangeMatchesNaive is the correctness argument: for every fixture and
// window, CloneRange must hold exactly the values a per-value filter would
// keep.
func TestCloneRangeMatchesNaive(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		for _, w := range cloneRangeWindows() {
			got := bm.CloneRange(w[0], w[1])
			want := naiveCloneRange(bm, w[0], w[1])
			assert.Truef(t, want.Equals(got),
				"%s [%d,%d): want card %d, got card %d", name, w[0], w[1],
				want.GetCardinality(), got.GetCardinality())
		}
	}
}

// TestCloneRangeMatchesRemoveRange compares against the clone-then-restrict
// sequence CloneRange exists to replace, including the serialized form -- a
// container-type difference that preserved the value set would still change
// what a caller writes to disk.
func TestCloneRangeMatchesRemoveRange(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		for _, w := range cloneRangeWindows() {
			got := bm.CloneRange(w[0], w[1])
			got.Remove(math.MaxUint64) // what AddRestricted does after restricting
			want := removeRangeCloneRange(bm, w[0], w[1])

			assert.Truef(t, want.Equals(got),
				"%s [%d,%d): want card %d, got card %d", name, w[0], w[1],
				want.GetCardinality(), got.GetCardinality())

			wantBytes, err := want.ToBytes()
			assert.NoError(t, err)
			gotBytes, err := got.ToBytes()
			assert.NoError(t, err)
			assert.Equalf(t, wantBytes, gotBytes, "%s [%d,%d): serialized forms differ", name, w[0], w[1])
		}
	}
}

// TestCloneRangeDoesNotAliasSource pins the ownership property callers rely on:
// the result must survive any mutation of the source, including a mutation of
// a container the source and the result would have shared under a plain Clone.
func TestCloneRangeDoesNotAliasSource(t *testing.T) {
	for _, cow := range []bool{false, true} {
		src := New()
		for i := uint64(0); i < 10000; i++ {
			src.Add(1<<32 | i)
			src.Add(2<<32 | i)
		}
		src.SetCopyOnWrite(cow)

		got := src.CloneRange(1<<32, 2<<32)
		before := got.GetCardinality()

		// Mutate the source hard, in every way a live caller might.
		src.RemoveRange(1<<32, 1<<32+5000)
		src.Add(1<<32 | 999999)
		src.AndNot(BitmapOf(1<<32 | 7))

		assert.Equalf(t, before, got.GetCardinality(),
			"copyOnWrite=%v: source mutation changed the restricted copy", cow)
		assert.Truef(t, got.Contains(1<<32|7),
			"copyOnWrite=%v: source AndNot reached into the restricted copy", cow)
		assert.Falsef(t, got.Contains(1<<32|999999),
			"copyOnWrite=%v: source Add reached into the restricted copy", cow)
	}
}

// TestCloneRangeLeavesSourceUnmodified is the other direction: restricting must
// not disturb the bitmap it read.
func TestCloneRangeLeavesSourceUnmodified(t *testing.T) {
	for name, bm := range cloneRangeFixtures(t) {
		before := bm.Clone()
		for _, w := range cloneRangeWindows() {
			_ = bm.CloneRange(w[0], w[1])
		}
		assert.Truef(t, before.Equals(bm), "%s: CloneRange modified its receiver", name)
	}
}
