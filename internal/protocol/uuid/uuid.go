// Package uuid ports the UUID FFI used by atuin_ai_core: RFC 9562 version 7
// generation and the RFC 4122-shaped validation the server applies to
// client-supplied session IDs.
//
// The implementation is hand-rolled on crypto/rand so goatuin needs no UUID
// dependency. Generation matches atuin_ai_core/ffi/atuin_ai_uuid_ffi.erl:
// a 48-bit unix-millisecond timestamp, the version 7 nibble, 12 random bits,
// the RFC 4122 variant bits, and 62 more random bits.
package uuid

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// Generate returns a new lowercase RFC 9562 UUIDv7 in canonical
// 8-4-4-4-12 form. Timestamps are unix milliseconds, so IDs generated in
// the same millisecond are ordered only by their random bits.
func Generate() string {
	var random [10]byte
	if _, err := rand.Read(random[:]); err != nil {
		// crypto/rand failure means the process cannot safely mint IDs.
		panic("uuid: crypto/rand failed: " + err.Error())
	}

	millis := uint64(time.Now().UnixMilli()) & 0xFFFFFFFFFFFF

	// The Erlang FFI splits the first 80 random bits as
	// <<RandA:12, RandB:62, _:6>>.
	randA := uint16(random[0])<<4 | uint16(random[1])>>4
	randB := uint64(random[1]&0x0F)<<58 |
		uint64(random[2])<<50 |
		uint64(random[3])<<42 |
		uint64(random[4])<<34 |
		uint64(random[5])<<26 |
		uint64(random[6])<<18 |
		uint64(random[7])<<10 |
		uint64(random[8])<<2 |
		uint64(random[9])>>6

	var raw [16]byte
	raw[0] = byte(millis >> 40)
	raw[1] = byte(millis >> 32)
	raw[2] = byte(millis >> 24)
	raw[3] = byte(millis >> 16)
	raw[4] = byte(millis >> 8)
	raw[5] = byte(millis)
	raw[6] = 0x70 | byte(randA>>8)
	raw[7] = byte(randA)
	raw[8] = 0x80 | byte(randB>>56)
	raw[9] = byte(randB >> 48)
	raw[10] = byte(randB >> 40)
	raw[11] = byte(randB >> 32)
	raw[12] = byte(randB >> 24)
	raw[13] = byte(randB >> 16)
	raw[14] = byte(randB >> 8)
	raw[15] = byte(randB)

	var out [36]byte
	hex.Encode(out[0:8], raw[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], raw[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], raw[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], raw[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], raw[10:16])
	return string(out[:])
}

// Valid reports whether s is an RFC 4122-shaped UUID: exactly 36 characters,
// dashes at positions 8, 13, 18 and 23, and hex digits (either case) in all
// five chunks. Version and variant are deliberately not checked - clients
// historically sent v4 IDs and the reference accepts any shaped UUID.
func Valid(s string) bool {
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			continue
		}
		if !isHex(s[i]) {
			return false
		}
	}
	return true
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
