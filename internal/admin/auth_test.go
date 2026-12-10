package admin

// Argon2id hashing tests (P3-03 acceptance): correct/wrong password, PHC
// parameter agility, malformed records failing closed, and a fuzz target for
// the MAC comparison.

import (
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

func TestHashPasswordRoundTrip(t *testing.T) {
	encoded, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	record, err := parsePHC(encoded)
	if err != nil {
		t.Fatalf("parsePHC(%q): %v", encoded, err)
	}
	if record.memory != Argon2Memory || record.time != Argon2Time || record.threads != Argon2Threads {
		t.Fatalf("parameters = m=%d,t=%d,p=%d, want m=%d,t=%d,p=%d (D9)",
			record.memory, record.time, record.threads, Argon2Memory, Argon2Time, Argon2Threads)
	}
	if len(record.hash) != int(Argon2KeyLen) {
		t.Fatalf("hash length = %d, want %d", len(record.hash), Argon2KeyLen)
	}
	if len(record.salt) != SaltLength {
		t.Fatalf("salt length = %d, want %d", len(record.salt), SaltLength)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=65536,t=1,p=4$") {
		t.Fatalf("PHC string %q does not carry the D9 parameters", encoded)
	}

	if ok, err := VerifyPassword("correct horse battery staple", encoded); err != nil || !ok {
		t.Fatalf("VerifyPassword(correct) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := VerifyPassword("wrong password", encoded); err != nil || ok {
		t.Fatalf("VerifyPassword(wrong) = %v, %v; want false, nil", ok, err)
	}
}

func TestHashPasswordUsesFreshSalt(t *testing.T) {
	first, err := HashPassword("same password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	second, err := HashPassword("same password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if first == second {
		t.Fatal("two hashes of one password are identical; salt is not random")
	}
	if ok, err := VerifyPassword("same password", second); err != nil || !ok {
		t.Fatalf("second hash does not verify: %v, %v", ok, err)
	}
}

// TestVerifyPasswordParameterAgility pins the acceptance row: a PHC record
// written with different parameters still verifies, because verification uses
// the record's parameters, not the current constants.
func TestVerifyPasswordParameterAgility(t *testing.T) {
	const password = "agile password"
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte(password), salt, 2, 32*1024, 2, 24)
	encoded := fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, 32*1024, 2, 2,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key))

	if ok, err := VerifyPassword(password, encoded); err != nil || !ok {
		t.Fatalf("VerifyPassword(agile record) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := VerifyPassword("not the password", encoded); err != nil || ok {
		t.Fatalf("VerifyPassword(wrong) = %v, %v; want false, nil", ok, err)
	}
}

// TestVerifyPasswordRejectsMalformed proves the parser fails closed: every bad
// record is an error and never a match, including records whose parameters
// would be dangerous to derive.
func TestVerifyPasswordRejectsMalformed(t *testing.T) {
	valid, err := HashPassword("password")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	parts := strings.Split(valid, "$")
	salt, hash := parts[4], parts[5]

	cases := map[string]string{
		"empty":             "",
		"not phc":           "plaintext",
		"too few fields":    "$argon2id$v=19$m=65536,t=1,p=4$" + salt,
		"too many fields":   valid + "$extra",
		"wrong algorithm":   "$argon2i$v=19$m=65536,t=1,p=4$" + salt + "$" + hash,
		"wrong version":     "$argon2id$v=16$m=65536,t=1,p=4$" + salt + "$" + hash,
		"missing version":   "$argon2id$m=65536,t=1,p=4$" + salt + "$" + hash,
		"zero memory":       "$argon2id$v=19$m=0,t=1,p=4$" + salt + "$" + hash,
		"zero time":         "$argon2id$v=19$m=65536,t=0,p=4$" + salt + "$" + hash,
		"zero threads":      "$argon2id$v=19$m=65536,t=1,p=0$" + salt + "$" + hash,
		"huge memory":       "$argon2id$v=19$m=4294967295,t=1,p=4$" + salt + "$" + hash,
		"huge time":         "$argon2id$v=19$m=65536,t=4294967295,p=4$" + salt + "$" + hash,
		"threads overflow":  "$argon2id$v=19$m=65536,t=1,p=256$" + salt + "$" + hash,
		"duplicate memory":  "$argon2id$v=19$m=65536,m=65536,t=1,p=4$" + salt + "$" + hash,
		"unknown parameter": "$argon2id$v=19$m=65536,t=1,p=4,x=1$" + salt + "$" + hash,
		"missing parameter": "$argon2id$v=19$m=65536,t=1$" + salt + "$" + hash,
		"malformed param":   "$argon2id$v=19$m=65536,t=1,p$" + salt + "$" + hash,
		"bad salt base64":   "$argon2id$v=19$m=65536,t=1,p=4$!!!!$" + hash,
		"short salt":        "$argon2id$v=19$m=65536,t=1,p=4$AA$" + hash,
		"bad hash base64":   "$argon2id$v=19$m=65536,t=1,p=4$" + salt + "$!!!!",
		"short hash":        "$argon2id$v=19$m=65536,t=1,p=4$" + salt + "$AA",
		"empty hash":        "$argon2id$v=19$m=65536,t=1,p=4$" + salt + "$",
	}

	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			ok, err := VerifyPassword("password", encoded)
			if ok {
				t.Fatalf("VerifyPassword(%q) matched, want fail closed", encoded)
			}
			if err == nil {
				t.Fatalf("VerifyPassword(%q) error = nil, want an error", encoded)
			}
		})
	}
}

// FuzzVerifyPassword checks the MAC comparison fails closed: arbitrary input
// never panics, and a positive answer is only possible when the record parsed
// and the derived key really equals the stored hash.
func FuzzVerifyPassword(f *testing.F) {
	valid, err := HashPassword("fuzz seed password")
	if err != nil {
		f.Fatalf("HashPassword: %v", err)
	}
	f.Add("fuzz seed password", valid)
	f.Add("wrong", valid)
	f.Add("", "")
	f.Add("x", "$argon2id$v=19$m=65536,t=1,p=4$not-base64!$also-not")

	f.Fuzz(func(t *testing.T, password, encoded string) {
		ok, err := VerifyPassword(password, encoded)
		if !ok {
			return
		}
		record, parseErr := parsePHC(encoded)
		if parseErr != nil {
			t.Fatalf("VerifyPassword returned a match (err %v) for unparsable PHC %q", err, encoded)
		}
		key := argon2.IDKey([]byte(password), record.salt, record.time, record.memory, record.threads, uint32(len(record.hash)))
		if subtle.ConstantTimeCompare(key, record.hash) != 1 {
			t.Fatalf("VerifyPassword returned a match for a mismatching MAC: %q", encoded)
		}
	})
}

// TestUnknownUsernameStillDerives proves the L5 timing equalization at the
// handler level without measuring time: an unknown username must still pay the
// 64 MiB Argon2id allocation, which dominates the request's cumulative
// allocation counter. A miss that skipped the derivation would show only a few
// KiB.
func TestUnknownUsernameStillDerives(t *testing.T) {
	env := newShellEnv(t, nil)

	response := env.get(t, "/admin/login")
	token := csrfField(t, readShellBody(t, response))

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	response = env.postForm(t, "/admin/login", url.Values{
		"username":   {"nobody-here"},
		"password":   {"whatever"},
		"csrf_token": {token},
	})
	readShellBody(t, response)

	runtime.ReadMemStats(&after)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown-user login status = %d, want 401", response.StatusCode)
	}
	const argonMemory = 64 << 20
	if delta := after.TotalAlloc - before.TotalAlloc; delta < argonMemory/2 {
		t.Fatalf("allocated %d bytes for an unknown username; want at least %d (Argon2id m=64MiB) - the timing equalizer did not run", delta, argonMemory/2)
	}
}
