package main

// Admin account bootstrap (P3-03): the only way to create or re-key an admin
// user. There is deliberately no first-visit web wizard - the spec keeps the
// credential ceremony off the HTTP surface.
//
//	goatuin admin adduser -db <path> -user <name>
//	goatuin admin passwd  -db <path> -user <name>
//
// The password is read from stdin with terminal echo disabled when stdin is a
// terminal; it never appears in argv, so it cannot leak through the process
// list or shell history.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/amurru/goatuin/internal/admin"
	"github.com/amurru/goatuin/internal/store"
)

// runAdmin dispatches `goatuin admin <subcommand>`. Exit codes follow the main
// CLI: 0 success, 1 runtime failure, 2 usage.
func runAdmin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		adminUsage(stderr)
		return 2
	}
	switch args[0] {
	case "adduser":
		return runAdminSetPassword("admin adduser", args[1:], stdin, stdout, stderr, false)
	case "passwd":
		return runAdminSetPassword("admin passwd", args[1:], stdin, stdout, stderr, true)
	default:
		fmt.Fprintf(stderr, "goatuin admin: unknown subcommand %q\n", args[0])
		adminUsage(stderr)
		return 2
	}
}

// adminUsage documents the subcommand family.
func adminUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: goatuin admin adduser -db <path> -user <name>")
	fmt.Fprintln(w, "       goatuin admin passwd  -db <path> -user <name>")
}

// runAdminSetPassword implements adduser (update=false) and passwd
// (update=true): parse flags, prompt, hash, then insert or update.
func runAdminSetPassword(name string, args []string, stdin io.Reader, stdout, stderr io.Writer, update bool) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	dbPath := flags.String("db", "", "path to the goatuin SQLite database")
	username := flags.String("user", "", "admin username")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *dbPath == "" || *username == "" {
		fmt.Fprintf(stderr, "goatuin %s: -db and -user are required\n", name)
		flags.Usage()
		return 2
	}

	password, err := promptPassword(stdin, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "goatuin %s: read password: %v\n", name, err)
		return 1
	}
	if password == "" {
		fmt.Fprintf(stderr, "goatuin %s: password must not be empty\n", name)
		return 1
	}
	passwordPHC, err := admin.HashPassword(password)
	if err != nil {
		fmt.Fprintf(stderr, "goatuin %s: %v\n", name, err)
		return 1
	}

	st, err := openStore(*dbPath, nil)
	if err != nil {
		fmt.Fprintf(stderr, "goatuin %s: %v\n", name, err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()

	if update {
		user, lookupErr := st.UserByUsername(ctx, *username)
		if lookupErr != nil {
			fmt.Fprintf(stderr, "goatuin %s: %v\n", name, lookupErr)
			return 1
		}
		if err := st.UpdatePassword(ctx, user.ID, passwordPHC); err != nil {
			fmt.Fprintf(stderr, "goatuin %s: %v\n", name, err)
			return 1
		}
		fmt.Fprintf(stdout, "password updated for admin user %q\n", *username)
		return 0
	}

	if _, err := st.CreateUser(ctx, store.User{Username: *username, PasswordPHC: passwordPHC}); err != nil {
		fmt.Fprintf(stderr, "goatuin %s: %v\n", name, err)
		return 1
	}
	fmt.Fprintf(stdout, "admin user %q created\n", *username)
	return 0
}

// promptPassword reads one password line. On a terminal it disables echo (and
// restores it before returning); on a pipe or file it reads a plain line, which
// keeps the command scriptable and testable. The prompt goes to stderr so
// stdout stays machine-readable.
func promptPassword(stdin io.Reader, stderr io.Writer) (string, error) {
	fmt.Fprint(stderr, "Password: ")
	if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		raw, err := term.ReadPassword(int(file.Fd()))
		fmt.Fprintln(stderr)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
