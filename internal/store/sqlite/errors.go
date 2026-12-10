package sqlite

// Driver error classification: the store seam distinguishes "not found" and
// "conflict" from real failures, and the SQLite driver reports both through
// extended result codes.

import (
	"errors"
	"strings"

	sqlite "modernc.org/sqlite"
)

// SQLite primary/extended result codes used here.
const (
	sqliteConstraint           = 19
	sqliteConstraintUnique     = sqliteConstraint | (8 << 8)
	sqliteConstraintPrimaryKey = sqliteConstraint | (6 << 8)
)

// isUniqueViolation reports whether err is a UNIQUE or PRIMARY KEY constraint
// failure (duplicate username, session token hash, playground key, ...).
func isUniqueViolation(err error) bool {
	var driverErr *sqlite.Error
	if errors.As(err, &driverErr) {
		code := driverErr.Code()
		if code == sqliteConstraintUnique || code == sqliteConstraintPrimaryKey {
			return true
		}
	}
	message := err.Error()
	return strings.Contains(message, "UNIQUE constraint failed") ||
		strings.Contains(message, "PRIMARY KEY must be unique")
}
