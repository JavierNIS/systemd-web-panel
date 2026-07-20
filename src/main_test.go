package main

/*
Shared test setup.

Two things every test in this package relies on live here: the working
directory fix, and a way to build an *application without touching the
system bus.
*/

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"testing"
)

/*
TestMain moves the working directory to the repo root before any test runs.

newTemplateCache reads "./ui/html/...", paths that are relative to wherever
the process was started, in production that is WorkingDirectory in the unit
file, but `go test` starts each package in its own source directory, so
without this every template lookup would fail.
*/
func TestMain(m *testing.M) {
	if err := os.Chdir(".."); err != nil {
		fmt.Fprintln(os.Stderr, "chdir to repo root:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

/*
testPasswordHash builds a valid password record using a deliberately low
iteration count.

The production 600000 iterations take roughly 90ms per verification, which
is the entire point in production and unbearable in a test suite that
verifies passwords dozens of times. This works precisely because the
iteration count is stored inside the record rather than assumed at verify
time, verifyPassword reads it back and uses it, so a cheap record verifies
cheaply with no special-casing in the production path.
*/
func testPasswordHash(t *testing.T, password string) string {
	t.Helper()

	const testIterations = 1000
	salt := []byte("0123456789abcdef")

	key, err := pbkdf2.Key(sha256.New, password, salt, testIterations, pbkdf2KeyLength)
	if err != nil {
		t.Fatalf("deriving test key: %v", err)
	}

	return fmt.Sprintf("pbkdf2$sha256$%d$%s$%s",
		testIterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	)
}

// newTestApp builds an application wired for HTTP tests. systemd is left nil
// on purpose: no test here reaches a handler that touches the bus, and a nil
// panic is a louder failure than a silently stubbed one if that ever changes.
func newTestApp(t *testing.T, password string) *application {
	t.Helper()

	templates, err := newTemplateCache()
	if err != nil {
		t.Fatalf("building template cache: %v", err)
	}

	cfg := &config{
		ListenAddr:        "127.0.0.1:0",
		PasswordHash:      testPasswordHash(t, password),
		SessionTTLMinutes: 60,
	}

	return &application{
		templates: templates,
		config:    cfg,
		sessions:  newSessionStore(cfg.sessionTTL()),
		throttle:  newLoginThrottle(),
	}
}
