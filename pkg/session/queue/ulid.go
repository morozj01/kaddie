package queue

import (
	"crypto/rand"
	"encoding/binary"
	"time"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newULID returns a ULID: 48 bits of millisecond time and 80 random bits in
// 26 Crockford base32 characters, so IDs sort by creation time. It is small
// enough to own, and avoids a dependency for an ID format that is fixed.
func newULID(t time.Time) string {
	var rnd [10]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		panic("queue: crypto/rand: " + err.Error())
	}
	ms := uint64(t.UnixMilli()) & (1<<48 - 1)
	hi := ms<<16 | uint64(binary.BigEndian.Uint16(rnd[:2]))
	lo := binary.BigEndian.Uint64(rnd[2:])
	var out [26]byte
	for i := 25; i >= 0; i-- {
		out[i] = crockford[lo&31]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}
	return string(out[:])
}
