package uuid

import (
	"encoding/hex"
	"regexp"
	"strconv"
	"testing"
	"time"
)

var v7Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestGenerateShapeUniquenessAndTimestamps(t *testing.T) {
	const count = 1000
	seen := make(map[string]struct{}, count)
	previousTimestamp := uint64(0)
	for i := 0; i < count; i++ {
		id := Generate()
		if !v7Pattern.MatchString(id) {
			t.Fatalf("id %q does not match RFC 9562 v7 shape", id)
		}
		if _, duplicate := seen[id]; duplicate {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = struct{}{}

		timestamp, err := strconv.ParseUint(id[0:8]+id[9:13], 16, 64)
		if err != nil {
			t.Fatalf("parse timestamp from %q: %v", id, err)
		}
		if timestamp < previousTimestamp {
			t.Fatalf("timestamp went backwards: %d after %d", timestamp, previousTimestamp)
		}
		previousTimestamp = timestamp
	}
}

func TestGenerateTimestampIsUnixMilliseconds(t *testing.T) {
	before := uint64(time.Now().UnixMilli())
	id := Generate()
	after := uint64(time.Now().UnixMilli())

	timestamp, err := strconv.ParseUint(id[0:8]+id[9:13], 16, 64)
	if err != nil {
		t.Fatalf("parse timestamp: %v", err)
	}
	if timestamp < before || timestamp > after {
		t.Fatalf("timestamp %d outside [%d, %d]", timestamp, before, after)
	}
}

func TestGenerateVersionAndVariantBits(t *testing.T) {
	for i := 0; i < 100; i++ {
		id := Generate()
		if id[14] != '7' {
			t.Fatalf("version nibble of %q is %q, want 7", id, id[14])
		}
		switch id[19] {
		case '8', '9', 'a', 'b':
		default:
			t.Fatalf("variant nibble of %q is %q, want 8/9/a/b", id, id[19])
		}
	}
}

func TestGenerateIsLowercase(t *testing.T) {
	id := Generate()
	for i := 0; i < len(id); i++ {
		if id[i] >= 'A' && id[i] <= 'Z' {
			t.Fatalf("id %q contains uppercase hex", id)
		}
	}
}

func TestValidAcceptsRFC4122ShapedUUIDs(t *testing.T) {
	valid := []string{
		"550e8400-e29b-41d4-a716-446655440000", // v4, lowercase
		"550E8400-E29B-41D4-A716-446655440000", // v4, uppercase
		"0190a5c2-7f3a-7c2b-9d4e-8f1a2b3c4d5e", // v7
		"00000000-0000-0000-0000-000000000000", // nil UUID is RFC-shaped
		"ffffffff-ffff-ffff-ffff-ffffffffffff", // all hex, all f
		Generate(),
	}
	for _, id := range valid {
		if !Valid(id) {
			t.Fatalf("Valid(%q) = false, want true", id)
		}
	}
}

func TestValidRejectsMalformedUUIDs(t *testing.T) {
	valid := "550e8400-e29b-41d4-a716-446655440000"
	misplacedDash := []byte(valid)
	misplacedDash[13] = '0'
	misplacedDash[14] = '-'
	nonHex := []byte(valid)
	nonHex[0] = 'g'

	invalid := []string{
		"",
		valid[:35],            // too short
		valid + "0",           // too long
		"{" + valid + "}",     // braces
		"urn:uuid:" + valid,   // urn prefix
		string(nonHex),        // non-hex chunk
		string(misplacedDash), // dash at the wrong position
		"550e8400-e29b-41d4-a716-44665544000z",
		"550e8400e29b-41d4-a716-4466554400000",
		"550e8400-e29b-41d4-a716-44665544000", // 35 chars
	}
	for _, id := range invalid {
		if Valid(id) {
			t.Fatalf("Valid(%q) = true, want false", id)
		}
	}
}

func TestValidDoesNotCheckVersion(t *testing.T) {
	// The reference validator accepts any hex version nibble.
	for _, version := range []string{"0", "4", "7", "f"} {
		id := "550e8400-e29b-" + version + "1d4-a716-446655440000"
		if !Valid(id) {
			t.Fatalf("Valid(%q) = false, want true", id)
		}
	}
}

func TestValidDoesNotCheckVariant(t *testing.T) {
	for _, variant := range []string{"0", "4", "8", "b", "f"} {
		id := "550e8400-e29b-41d4-" + variant + "716-446655440000"
		if !Valid(id) {
			t.Fatalf("Valid(%q) = false, want true", id)
		}
	}
}

func TestGeneratedIDsAreValid(t *testing.T) {
	for i := 0; i < 100; i++ {
		id := Generate()
		if !Valid(id) {
			t.Fatalf("Valid(Generate()) = false for %q", id)
		}
		if _, err := hex.DecodeString(id[0:8] + id[9:13] + id[14:18] + id[19:23] + id[24:36]); err != nil {
			t.Fatalf("id %q is not hex: %v", id, err)
		}
	}
}
