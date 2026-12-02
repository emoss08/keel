package keel

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"time"
)

// crockford is the Crockford base32 alphabet ULIDs are written in.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// DerivedID returns the ID a row named key always gets: prefix followed by a ULID whose time is the
// Unix epoch and whose 80 bits of entropy are the first ten bytes of sha256(key), in upper-case
// Crockford base32. The same prefix and key give the same ID in every process, on every machine and
// in every database, so data seeds know a row's ID before anything runs, and two databases that
// seed the same key agree on it.
//
// keel's data seeds derive a keyed row's ID from "<table>/<key>" (DerivedID("usr_",
// "users/devadmin")). Because the time is zero, derived IDs sort before every ID minted at run time.
func DerivedID(prefix, key string) string {
	sum := sha256.Sum256([]byte(key))
	var id [16]byte
	copy(id[6:], sum[:10])
	b := make([]byte, len(prefix), len(prefix)+26)
	copy(b, prefix)
	return string(appendULID(b, id))
}

// NewULID returns prefix followed by a new ULID: the current Unix time in milliseconds and 80
// random bits, in upper-case Crockford base32, the form DerivedID writes. Data seeds give outbox
// events their IDs with it.
func NewULID(prefix string) string {
	var id [16]byte
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(time.Now().UnixMilli()))
	copy(id[:6], ms[2:])
	_, _ = rand.Read(id[6:])
	b := make([]byte, len(prefix), len(prefix)+26)
	copy(b, prefix)
	return string(appendULID(b, id))
}

// appendULID appends the 26-character text of the 128-bit ULID id: two zero bits, then id, in
// groups of five bits from the most significant.
func appendULID(b []byte, id [16]byte) []byte {
	for i := range 26 {
		bit := i*5 - 2
		var v uint16
		for j := range 5 {
			p := bit + j
			v <<= 1
			if p >= 0 && id[p/8]&(0x80>>(p%8)) != 0 {
				v |= 1
			}
		}
		b = append(b, crockford[v])
	}
	return b
}
