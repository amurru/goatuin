package main

// Admin CLI tests (P3-03): adduser inserts, passwd updates, the password never
// appears in argv or output, and the main dispatcher routes `admin`.

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/admin"
)

// runAdminCommand drives runAdmin with a scripted stdin.
func runAdminCommand(t *testing.T, stdin string, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runAdmin(args, strings.NewReader(stdin), &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestAdminAddUserThenPasswd(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "goatuin.db")

	stdout, stderr, code := runAdminCommand(t, "first password\n", "adduser", "-db", dbPath, "-user", "ops")
	if code != 0 {
		t.Fatalf("adduser exit = %d, want 0 (stdout %q stderr %q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "Password:") {
		t.Errorf("stderr = %q, want a password prompt", stderr)
	}
	if strings.Contains(stdout+stderr, "first password") {
		t.Fatal("the password was echoed to the terminal streams")
	}

	st, err := openStore(dbPath, nil)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	user, err := st.UserByUsername(context.Background(), "ops")
	if err != nil {
		t.Fatalf("UserByUsername: %v", err)
	}
	if ok, verifyErr := admin.VerifyPassword("first password", user.PasswordPHC); verifyErr != nil || !ok {
		t.Fatalf("stored hash does not verify: %v, %v", ok, verifyErr)
	}
	if ok, _ := admin.VerifyPassword("other", user.PasswordPHC); ok {
		t.Fatal("stored hash verifies a wrong password")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	stdout, stderr, code = runAdminCommand(t, "second password\n", "passwd", "-db", dbPath, "-user", "ops")
	if code != 0 {
		t.Fatalf("passwd exit = %d, want 0 (stdout %q stderr %q)", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "second password") {
		t.Fatal("the new password was echoed")
	}

	st, err = openStore(dbPath, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st.Close()
	updated, err := st.UserByUsername(context.Background(), "ops")
	if err != nil {
		t.Fatalf("UserByUsername after passwd: %v", err)
	}
	if updated.ID != user.ID {
		t.Fatalf("passwd changed the user ID %d -> %d", user.ID, updated.ID)
	}
	if ok, verifyErr := admin.VerifyPassword("second password", updated.PasswordPHC); verifyErr != nil || !ok {
		t.Fatalf("new hash does not verify: %v, %v", ok, verifyErr)
	}
	if ok, _ := admin.VerifyPassword("first password", updated.PasswordPHC); ok {
		t.Fatal("old password still verifies after passwd")
	}
}

func TestAdminCommandErrors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "goatuin.db")

	cases := []struct {
		name   string
		stdin  string
		args   []string
		code   int
		anchor string
	}{
		{"no subcommand", "", nil, 2, "usage: goatuin admin"},
		{"unknown subcommand", "", []string{"nope"}, 2, "unknown subcommand"},
		{"missing db", "pw\n", []string{"adduser", "-user", "ops"}, 2, "-db and -user are required"},
		{"missing user", "pw\n", []string{"adduser", "-db", dbPath}, 2, "-db and -user are required"},
		{"empty password", "\n", []string{"adduser", "-db", dbPath, "-user", "ops"}, 1, "password must not be empty"},
		{"passwd unknown user", "pw\n", []string{"passwd", "-db", dbPath, "-user", "ghost"}, 1, "not found"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			stdout, stderr, code := runAdminCommand(t, testCase.stdin, testCase.args...)
			if code != testCase.code {
				t.Fatalf("exit = %d, want %d (stdout %q stderr %q)", code, testCase.code, stdout, stderr)
			}
			if !strings.Contains(stderr, testCase.anchor) {
				t.Errorf("stderr = %q, want it to mention %q", stderr, testCase.anchor)
			}
		})
	}
}

func TestAdminAddUserDuplicateFails(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "goatuin.db")
	if _, stderr, code := runAdminCommand(t, "pw\n", "adduser", "-db", dbPath, "-user", "ops"); code != 0 {
		t.Fatalf("first adduser exit = %d (stderr %q)", code, stderr)
	}
	_, stderr, code := runAdminCommand(t, "pw\n", "adduser", "-db", dbPath, "-user", "ops")
	if code != 1 {
		t.Fatalf("duplicate adduser exit = %d, want 1 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stderr, "conflict") {
		t.Errorf("stderr = %q, want a conflict error", stderr)
	}
}

func TestRunDispatchesAdminSubcommand(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "goatuin.db")
	var stdout, stderr bytes.Buffer
	code := runWithInput(
		[]string{"admin", "adduser", "-db", dbPath, "-user", "ops"},
		strings.NewReader("dispatch password\n"),
		&stdout, &stderr,
		func() time.Time { return time.Now().UTC() },
	)
	if code != 0 {
		t.Fatalf("dispatch exit = %d, want 0 (stdout %q stderr %q)", code, stdout.String(), stderr.String())
	}

	st, err := openStore(dbPath, nil)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	defer st.Close()
	user, err := st.UserByUsername(context.Background(), "ops")
	if err != nil {
		t.Fatalf("UserByUsername: %v", err)
	}
	if ok, verifyErr := admin.VerifyPassword("dispatch password", user.PasswordPHC); verifyErr != nil || !ok {
		t.Fatalf("stored hash does not verify: %v, %v", ok, verifyErr)
	}
}
