package main

/*
loadConfig is the last thing standing between a broken config file and a
service-control panel that starts anyway. Its job is to refuse, loudly, in
every case where it cannot guarantee that logins will be checked, so these
tests are mostly about what it *rejects*.
*/

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeConfig drops a config file in a temp dir and returns its path.
func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing test config: %v", err)
	}
	return path
}

func TestLoadConfigValid(t *testing.T) {
	hash := testPasswordHash(t, "portable")
	path := writeConfig(t, `{
		"listen_addr": "127.0.0.1:16767",
		"password_hash": "`+hash+`",
		"session_ttl_minutes": 60,
		"secure_cookie": true,
		"docker_enabled": true
	}`)

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}

	if cfg.ListenAddr != "127.0.0.1:16767" {
		t.Errorf("ListenAddr = %q", cfg.ListenAddr)
	}
	if !cfg.SecureCookie {
		t.Error("SecureCookie was not read back")
	}
	if !cfg.DockerEnabled {
		t.Error("DockerEnabled was not read back")
	}
	if got := cfg.sessionTTL(); got != time.Hour {
		t.Errorf("sessionTTL = %v, want 1h", got)
	}
}

/*
Every one of these must fail. A config that cannot authenticate anyone but
starts anyway would expose the panel completely, the failure has to happen
at startup, where it is visible in the journal, not at the first login
attempt.
*/
func TestLoadConfigRejectsUnusable(t *testing.T) {
	valid := testPasswordHash(t, "portable")

	cases := map[string]string{
		"empty file":       ``,
		"not json":         `this is not json`,
		"empty object":     `{}`,
		"null hash":        `{"password_hash": null}`,
		"empty hash":       `{"password_hash": ""}`,
		"malformed hash":   `{"password_hash": "hunter2"}`,
		"truncated hash":   `{"password_hash": "pbkdf2$sha256$600000"}`,
		"unknown kdf":      `{"password_hash": "scrypt$sha256$600000$c2FsdA$a2V5"}`,
		"zero iterations":  `{"password_hash": "pbkdf2$sha256$0$c2FsdA$a2V5"}`,
		"trailing comma":   `{"password_hash": "` + valid + `",}`,
		"array not object": `["` + valid + `"]`,
	}

	for name, contents := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfig(writeConfig(t, contents)); err == nil {
				t.Error("loadConfig accepted a config that cannot authenticate anyone")
			}
		})
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	if _, err := loadConfig(filepath.Join(t.TempDir(), "does-not-exist.json")); err == nil {
		t.Error("loadConfig accepted a missing config file")
	}
}

/*
An omitted listen_addr must fall back to loopback, never to the zero value.
Defaulting to "" would make ListenAndServe bind every interface, quietly
turning a config typo into a panel exposed to the whole network.
*/
func TestLoadConfigDefaultsToLoopback(t *testing.T) {
	hash := testPasswordHash(t, "portable")
	cfg, err := loadConfig(writeConfig(t, `{"password_hash": "`+hash+`"}`))
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}

	if cfg.ListenAddr != defaultListenAddr {
		t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, defaultListenAddr)
	}
	if cfg.ListenAddr == "" {
		t.Fatal("empty ListenAddr would bind all interfaces")
	}
}

// A missing or nonsensical TTL must fall back to the default rather than
// producing sessions that expire instantly or never.
func TestSessionTTLFallback(t *testing.T) {
	cases := map[int]time.Duration{
		0:    defaultSessionTTL,
		-1:   defaultSessionTTL,
		-999: defaultSessionTTL,
		30:   30 * time.Minute,
		480:  8 * time.Hour,
	}
	for minutes, want := range cases {
		cfg := &config{SessionTTLMinutes: minutes}
		if got := cfg.sessionTTL(); got != want {
			t.Errorf("sessionTTL with %d minutes = %v, want %v", minutes, got, want)
		}
	}
}
