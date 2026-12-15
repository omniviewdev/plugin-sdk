package signals

import (
	"encoding/binary"
	"hash/maphash"
)

const (
	// minSetSlots is the fewest slots that a rowSet has.
	minSetSlots = 8
	// slotsPerRow is how many slots a rowSet has for each row that it may hold, so that it is at most half full and a
	// probe ends soon.
	slotsPerRow = 2
	// refWidthBytes is the bytes of a number that is hashed.
	refWidthBytes = 4
)

// rowSet finds the rows of a column that hold what an earlier row held. It is an open-addressing table made once, for
// the most rows that it will see, which is the only allocation of a check for duplicates. Rows are told apart by what
// the caller compares and never by their hash alone, so it is exact, and the hash is seeded afresh for each check, so
// that no plugin can choose rows that probe alike.
type rowSet struct {
	// slots hold the row plus one of the row that took the slot, and zero for a slot that is free.
	slots []uint32
	mask  uint64
	seed  maphash.Seed
}

// newRowSet makes a set for at most rows rows.
func newRowSet(rows int) rowSet {
	size := minSetSlots
	for size < slotsPerRow*rows {
		size <<= 1
	}
	//nolint:gosec // The size is a power of two of at least minSetSlots, so that it converts and has a mask.
	return rowSet{slots: make([]uint32, size), mask: uint64(size - 1), seed: maphash.MakeSeed()}
}

// hashBytes returns the hash of a value that is bytes.
func (s *rowSet) hashBytes(b []byte) uint64 { return maphash.Bytes(s.seed, b) }

// hashRef returns the hash of a number.
func (s *rowSet) hashRef(n uint32) uint64 {
	var b [refWidthBytes]byte
	binary.LittleEndian.PutUint32(b[:], n)
	return maphash.Bytes(s.seed, b[:])
}

// add adds row, which hashes to hash, to the set, unless an earlier row is the same as it, which same says of each row
// that probes alike. It reports whether there is one, and then leaves the set as it was.
func (s *rowSet) add(hash uint64, row int, same func(earlier int) bool) bool {
	for i := hash & s.mask; ; i = (i + 1) & s.mask {
		slot := s.slots[i]
		if slot == 0 {
			s.slots[i] = u32(row) + 1
			return false
		}
		if same(int(slot) - 1) {
			return true
		}
	}
}
