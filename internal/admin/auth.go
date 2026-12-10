package admin

// Argon2id password hashing for admin accounts (P3-03, D9).
//
// Hashes are stored as PHC strings:
//
//	$argon2id$v=19$m=65536,t=1,p=4$<salt>$<hash>
//
// Verification parses the parameters out of the record instead of assuming
// the current constants, so a stored hash keeps verifying after a parameter
// change (parameter agility). The MAC comparison is constant-time and every
// malformed input fails closed: an error or a false result, never a match.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters fixed by D9: t=1, m=64 MiB, p=4, 32-byte key.
const (
	// Argon2Time is the number of passes over memory.
	Argon2Time uint32 = 1
	// Argon2Memory is the memory cost in KiB (64 MiB).
	Argon2Memory uint32 = 64 * 1024
	// Argon2Threads is the parallelism degree.
	Argon2Threads uint8 = 4
	// Argon2KeyLen is the derived key length in bytes.
	Argon2KeyLen uint32 = 32
	// SaltLength is the per-user random salt length in bytes.
	SaltLength = 16
)

// Bounds on a parsed PHC record. They exist so a corrupt or hostile record can
// never turn verification into an unbounded allocation: anything outside is
// rejected before Argon2id runs.
const (
	algorithmArgon2id = "argon2id"
	maxMemoryKiB      = 256 * 1024 // 256 MiB, 4x the D9 default
	maxTime           = 16
	minSaltLength     = 8
	maxSaltLength     = 64
	minHashLength     = 16
	maxHashLength     = 64
)

// ErrInvalidPHC marks a password hash record that cannot be trusted. Callers
// must treat it (and any other error) as "not verified".
var ErrInvalidPHC = errors.New("admin: invalid password hash")

// phcRecord is one parsed Argon2id PHC string.
type phcRecord struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	hash    []byte
}

// HashPassword derives an Argon2id hash with the D9 parameters and a fresh
// random salt, returning the PHC string the store persists.
func HashPassword(password string) (string, error) {
	salt := make([]byte, SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("admin: read password salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, Argon2Time, Argon2Memory, Argon2Threads, Argon2KeyLen)
	defer clear(key)

	return fmt.Sprintf("$%s$v=%d$m=%d,t=%d,p=%d$%s$%s",
		algorithmArgon2id, argon2.Version,
		Argon2Memory, Argon2Time, Argon2Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword reports whether password matches the PHC record. The
// comparison is constant-time over the derived key (subtle.ConstantTimeCompare
// over equal-length byte slices). A parse or derivation failure is reported as
// an error and is never a match.
func VerifyPassword(password, encoded string) (bool, error) {
	record, err := parsePHC(encoded)
	if err != nil {
		return false, err
	}

	key := argon2.IDKey([]byte(password), record.salt, record.time, record.memory, record.threads, uint32(len(record.hash)))
	defer clear(key)
	return subtle.ConstantTimeCompare(key, record.hash) == 1, nil
}

// parsePHC decodes one Argon2id PHC string, validating the algorithm, the
// version, every parameter, and the encoded lengths. Unknown, duplicate, or
// out-of-range parameters are rejected (fail closed) rather than ignored.
func parsePHC(encoded string) (phcRecord, error) {
	var record phcRecord

	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" {
		return record, fmt.Errorf("%w: not a PHC string", ErrInvalidPHC)
	}
	if parts[1] != algorithmArgon2id {
		return record, fmt.Errorf("%w: algorithm %q", ErrInvalidPHC, parts[1])
	}

	versionText, ok := strings.CutPrefix(parts[2], "v=")
	if !ok {
		return record, fmt.Errorf("%w: missing version", ErrInvalidPHC)
	}
	version, err := strconv.Atoi(versionText)
	if err != nil || version != argon2.Version {
		return record, fmt.Errorf("%w: unsupported version %q", ErrInvalidPHC, versionText)
	}

	var seenMemory, seenTime, seenThreads bool
	for _, parameter := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(parameter, "=")
		if !ok {
			return record, fmt.Errorf("%w: malformed parameter %q", ErrInvalidPHC, parameter)
		}
		switch name {
		case "m":
			if seenMemory {
				return record, fmt.Errorf("%w: duplicate m", ErrInvalidPHC)
			}
			parsed, parseErr := strconv.ParseUint(value, 10, 32)
			if parseErr != nil {
				return record, fmt.Errorf("%w: m=%q", ErrInvalidPHC, value)
			}
			record.memory, seenMemory = uint32(parsed), true
		case "t":
			if seenTime {
				return record, fmt.Errorf("%w: duplicate t", ErrInvalidPHC)
			}
			parsed, parseErr := strconv.ParseUint(value, 10, 32)
			if parseErr != nil {
				return record, fmt.Errorf("%w: t=%q", ErrInvalidPHC, value)
			}
			record.time, seenTime = uint32(parsed), true
		case "p":
			if seenThreads {
				return record, fmt.Errorf("%w: duplicate p", ErrInvalidPHC)
			}
			parsed, parseErr := strconv.ParseUint(value, 10, 8)
			if parseErr != nil {
				return record, fmt.Errorf("%w: p=%q", ErrInvalidPHC, value)
			}
			record.threads, seenThreads = uint8(parsed), true
		default:
			return record, fmt.Errorf("%w: unknown parameter %q", ErrInvalidPHC, name)
		}
	}
	if !seenMemory || !seenTime || !seenThreads {
		return record, fmt.Errorf("%w: missing m, t or p", ErrInvalidPHC)
	}
	if record.memory == 0 || record.memory > maxMemoryKiB {
		return record, fmt.Errorf("%w: memory %d out of range", ErrInvalidPHC, record.memory)
	}
	if record.time == 0 || record.time > maxTime {
		return record, fmt.Errorf("%w: time %d out of range", ErrInvalidPHC, record.time)
	}
	if record.threads == 0 {
		return record, fmt.Errorf("%w: threads must be positive", ErrInvalidPHC)
	}

	record.salt, err = base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return record, fmt.Errorf("%w: salt: %v", ErrInvalidPHC, err)
	}
	if len(record.salt) < minSaltLength || len(record.salt) > maxSaltLength {
		return record, fmt.Errorf("%w: salt length %d out of range", ErrInvalidPHC, len(record.salt))
	}

	record.hash, err = base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return record, fmt.Errorf("%w: hash: %v", ErrInvalidPHC, err)
	}
	if len(record.hash) < minHashLength || len(record.hash) > maxHashLength {
		return record, fmt.Errorf("%w: hash length %d out of range", ErrInvalidPHC, len(record.hash))
	}

	return record, nil
}
