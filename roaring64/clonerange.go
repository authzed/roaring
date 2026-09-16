package roaring64

// CloneRange returns a new Bitmap holding exactly rb's values in
// [rangeStart, rangeEnd), leaving rb itself untouched. It is semantically
// identical to
//
//	c := rb.Clone()
//	c.RemoveRange(0, rangeStart)
//	c.RemoveRange(rangeEnd, math.MaxUint64)
//
// (modulo that sequence's inability to express an exclusive bound above
// math.MaxUint64, which leaves that single value behind -- CloneRange has no
// such quirk and drops it when rangeEnd is math.MaxUint64), but it never
// materializes the part it is about to throw away.
//
// That is the entire point. Clone-then-restrict deep-copies every top-level
// container in the source -- and Clone at the 64-bit level clones each 32-bit
// sub-bitmap, which in turn duplicates each of ITS internal containers, an
// ~8KB memcpy apiece for bitmap containers -- and RemoveRange then discards
// most of them by dropping pointers. A caller restricting to a narrow window
// of a wide bitmap therefore pays for the whole bitmap to get a slice of it.
// CloneRange visits only the top-level entries the range actually intersects,
// so the cost is proportional to the OUTPUT rather than to the input.
//
// Because a roaring64 top-level key is value>>32, a range whose bounds are
// both multiples of 2^32 aligns exactly to top-level entries: no entry
// straddles a bound, every selected sub-bitmap is copied wholesale, and no
// value is inspected. Ranges whose bounds are multiples of 2^32 always take
// this path, since they align exactly to top-level key boundaries. A
// range with unaligned bounds is still handled exactly, by trimming the one
// or two straddling entries with the same 32-bit RemoveRange the general path
// would have used -- a partial entry is never dropped and never kept whole.
//
// The result never shares any container with rb, whatever rb's copy-on-write
// setting: every selected sub-bitmap is deep-copied via Clone. Clone() at the
// 64-bit level is weaker than that -- on a copy-on-write source it shares
// containers and flags both sides -- so CloneRange's result is safe to mutate,
// and to hand to code that mutates it, under strictly more conditions than
// Clone's is. rb's own copy-on-write flag is carried over to the result so
// that a later Clone OF THE RESULT behaves the way a Clone of a Clone would
// have.
//
// An empty range (rangeStart >= rangeEnd) returns an empty Bitmap, matching
// RemoveRange's own treatment of a reversed range as a no-op removal of
// nothing.
func (rb *Bitmap) CloneRange(rangeStart, rangeEnd uint64) *Bitmap {
	out := New()
	out.highlowcontainer.copyOnWrite = rb.highlowcontainer.copyOnWrite
	if rangeStart >= rangeEnd {
		return out
	}

	hbStart := highbits(rangeStart)
	lbStart := lowbits(rangeStart)
	// The last INCLUDED value, so that an exclusive rangeEnd landing exactly on
	// a top-level boundary does not select the entry above it.
	hbLast := highbits(rangeEnd - 1)
	lbLast := lowbits(rangeEnd - 1)

	size := rb.highlowcontainer.size()
	pos := rb.highlowcontainer.getIndex(hbStart)
	if pos < 0 {
		// Not present: binarySearch returns -(insertion point)-1, so this is
		// the first entry with a key above hbStart.
		pos = -pos - 1
	}

	for ; pos < size; pos++ {
		key := rb.highlowcontainer.getKeyAtIndex(pos)
		if key > hbLast {
			break
		}
		c := rb.highlowcontainer.getContainerAtIndex(pos)

		// Only the first and last selected entries can straddle a bound, and
		// only when that bound is not itself top-level aligned.
		trimLow := key == hbStart && lbStart != 0
		trimHigh := key == hbLast && lbLast != maxLowBit

		clone := c.Clone()
		if trimLow {
			clone.RemoveRange(0, uint64(lbStart))
		}
		if trimHigh {
			clone.RemoveRange(uint64(lbLast)+1, uint64(maxLowBit)+1)
		}
		if clone.IsEmpty() {
			// A trimmed entry can empty out. Keeping it would leave an empty
			// container in the result, which Clone-then-RemoveRange does not
			// produce and which some consumers (roaring64.ParOr's empty
			// filtering, for one) treat differently from its absence.
			continue
		}
		out.highlowcontainer.appendContainer(key, clone, false)
	}
	return out
}
