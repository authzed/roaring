package roaring64

import "fmt"

// SubtractHighKeyOffset returns a new Bitmap whose values are all reduced by
// delta << 32. Every set value must be at least delta << 32; otherwise an
// error is returned rather than silently wrapping.
//
// Only the top-level 32-bit keys are reassigned; no value is decoded,
// re-encoded, or otherwise inspected. Each top-level entry's 32-bit
// sub-bitmap is duplicated via Clone() and reattached under its shifted key.
// Clone() itself walks that sub-bitmap's own internal (16-bit) containers and
// duplicates each one individually -- a slice copy for an array container, an
// ~8KB memcpy for a bitmap container, an O(runs) copy for a run container --
// so the real cost is proportional to the total number of internal
// containers across the whole bitmap, not to the number of top-level
// entries. That is still far cheaper than iterating and re-adding every
// value, which makes this suitable for rebasing a bitmap whose value range
// sits at a fixed multiple of 2^32 (for example, translating IDs that carry
// a namespace or shard prefix in their upper 32 bits).
//
// Clone() is unconditional rather than sharing containers via the library's
// copy-on-write flags (as appendCopy does when the source already opted in).
// Sharing is only safe once the source bitmap has called SetCopyOnWrite(true)
// and is guaranteed not to be mutated or shared with another goroutine for
// the rest of its lifetime (see (Bitmap).SetCopyOnWrite's own doc). This
// operation has no way to know whether its caller's source bitmap satisfies
// that. Sharing containers with a bitmap that is later mutated would let an
// unrelated write silently corrupt a result already returned from here, with
// no mutation call anywhere near the corrupted value. Cloning
// keeps the result's containers fully independent of rb's, so rb can be
// mutated (or its containers can be) any time after this call returns
// without affecting the result, matching what every other operation in this
// package that hands back a new Bitmap already guarantees its caller.
func (rb *Bitmap) SubtractHighKeyOffset(delta uint32) (*Bitmap, error) {
	out := New()
	size := rb.highlowcontainer.size()
	for pos := 0; pos < size; pos++ {
		key := rb.highlowcontainer.getKeyAtIndex(pos)
		if key < delta {
			return nil, fmt.Errorf(
				"high key %d is below offset %d; subtraction would wrap", key, delta,
			)
		}
		c := rb.highlowcontainer.getContainerAtIndex(pos)
		out.highlowcontainer.appendContainer(key-delta, c.Clone(), false)
	}
	return out, nil
}

// SubtractHighKeyOffsetInPlace is SubtractHighKeyOffset applied to rb itself:
// every value in rb is reduced by delta << 32, with no new Bitmap allocated
// and no container touched. On success rb holds exactly what
// SubtractHighKeyOffset would have returned; on error rb is left completely
// unmodified.
//
// This is the cheap form, and callers that own their receiver should prefer
// it. The whole operation is a rewrite of the top-level 32-bit key slice:
// every key shifts by the same delta, so ascending order is preserved by
// construction, no key can collide with another, and the containers hanging
// off those keys are neither read nor written -- so the cost is O(number of
// top-level keys) rather than SubtractHighKeyOffset's O(total internal
// containers across the whole bitmap). For a bitmap confined to one 32-bit
// key range, that is a single subtraction instead of a deep copy of every
// container in a multi-million-value bitmap.
//
// The precondition is ownership, and it is the caller's to establish: because
// this mutates rb rather than returning a new Bitmap, rb must not be a bitmap
// anyone else can still observe. That is exactly the condition
// SubtractHighKeyOffset's Clone exists to avoid needing (see its doc), so the
// allocating form remains the right choice for a caller holding a bitmap
// shared with a live index. Note that container SHARING on rb -- via
// copy-on-write, or via a union that adopted an input's containers by pointer
// -- is not a problem here, because no container is mutated; only rb's own
// key slice is, and a Bitmap's key slice is never shared with another Bitmap.
//
// The underflow check is a full pass before any key is written, so a bitmap
// containing even one key below delta is rejected with rb untouched rather
// than left half-shifted. Two passes over a slice of at most a few thousand
// uint32s costs nothing next to the guarantee.
func (rb *Bitmap) SubtractHighKeyOffsetInPlace(delta uint32) error {
	keys := rb.highlowcontainer.keys
	for _, key := range keys {
		if key < delta {
			return fmt.Errorf(
				"high key %d is below offset %d; subtraction would wrap", key, delta,
			)
		}
	}
	for i := range keys {
		keys[i] -= delta
	}
	return nil
}
