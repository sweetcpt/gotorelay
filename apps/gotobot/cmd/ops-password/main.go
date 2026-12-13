// Command ops-password prints an Argon2id password hash for the operations
// panel's ops_password_hash config key.
//
// The password is never echoed, logged or stored. Run it interactively and it
// prompts with echo disabled:
//
//	go run ./cmd/ops-password
//	Password:
//
// It also accepts a pipe, so a password manager or secret store can supply the
// value without it ever reaching the shell history or the process argument
// list, where any local user could read it with ps:
//
//	secret-manager-command | go run ./cmd/ops-password
//
// The prompt is written to stderr and the hash to stdout, so only the hash is
// captured by a redirect.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"gotobot/internal/server/ops"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ops-password:", err)
		os.Exit(1)
	}
}

func run() error {
	password, err := readPassword()
	if err != nil {
		return err
	}
	hash, err := ops.HashPassword(password)
	if err != nil {
		return err
	}
	// Only the hash is written to stdout, so it can be redirected straight
	// into a config file.
	fmt.Println(hash)
	fmt.Fprintln(os.Stderr, "add this as ops_password_hash in the GotoBot config (no quotes needed)")
	return nil
}

// readPassword reads the plaintext from either an interactive terminal or a
// pipe.
func readPassword() (string, error) {
	stat, err := os.Stdin.Stat()
	if err != nil {
		return "", err
	}
	if stat.Mode()&os.ModeCharDevice != 0 {
		return readPasswordFromTerminal()
	}
	reader := bufio.NewReader(os.Stdin)
	raw, err := reader.ReadString('\n')
	if err != nil && raw == "" {
		return "", errors.New("no password on stdin")
	}
	return parsePipedPassword(raw)
}

// readPasswordFromTerminal prompts on stderr and reads with echo disabled, so
// the plaintext never appears on screen or in the terminal scrollback.
func readPasswordFromTerminal() (string, error) {
	fmt.Fprint(os.Stderr, "Password: ")
	raw, err := term.ReadPassword(int(os.Stdin.Fd()))
	// The user's Enter key is not echoed either, so without this the next line
	// of output would start on the same row as the prompt.
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	// ReadPassword already returns the line without its terminator; trimming is
	// only a guard against a CR that survived on Windows.
	password := strings.TrimRight(string(raw), "\r\n")
	if password == "" {
		return "", errors.New("empty password")
	}
	return password, nil
}

// parsePipedPassword turns the raw text read from a pipe into a password.
//
// Only a trailing CR/LF is removed. Leading whitespace, internal whitespace and
// a trailing space are all part of the password, so trimming them would hash a
// different value than the one the operator set and lock them out.
func parsePipedPassword(raw string) (string, error) {
	password := strings.TrimRight(raw, "\r\n")
	if password == "" {
		return "", errors.New("empty password")
	}
	return password, nil
}
