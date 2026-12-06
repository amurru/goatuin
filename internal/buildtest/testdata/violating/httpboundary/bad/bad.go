// Package bad is a staged P1-13 fixture for the 3.2 net/http boundary check.
// It lives under testdata, so the Go toolchain never builds or runs it; the
// check's negative test scans this root directly.
package bad

import "net/http"

var _ = http.StatusOK
