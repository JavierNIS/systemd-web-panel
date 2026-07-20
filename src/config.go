package main

/*
Runtime configuration, read once at startup from a JSON file that
install.sh writes (default /etc/pswp/config.json).

Config lives outside the install directory on purpose: re-running
install.sh to drop in a new binary must not overwrite the admin's password
hash or listen address.
*/

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

const (
	defaultConfigPath = "/etc/pswp/config.json"
	defaultListenAddr = "127.0.0.1:16767"
	defaultSessionTTL = 8 * time.Hour
)

type config struct {
	/*
		ListenAddr defaults to loopback. A panel that can stop sshd should not
		become reachable from the LAN because someone forgot to configure it.
		Failing closed means a misconfigured install is unreachable rather
		than unprotected. Set "0.0.0.0:16767" to expose it directly.
	*/
	ListenAddr string `json:"listen_addr"`

	// PasswordHash is a PHC-style record: pbkdf2$sha256$<iter>$<salt>$<key>.
	// See hashPassword in auth.go for why the parameters travel with the hash.
	PasswordHash string `json:"password_hash"`

	SessionTTLMinutes int `json:"session_ttl_minutes"`

	/*
		SecureCookie adds the Secure attribute, which tells the browser to
		withhold the cookie over plain HTTP. It defaults to false because the
		panel itself speaks HTTP; it should be turned on once a TLS-terminating proxy sits
		in front, otherwise the browser will refuse to send the cookie back
		and login will appear to silently fail.
	*/
	SecureCookie bool `json:"secure_cookie"`

	/*
		DockerEnabled reflects whether install.sh was run with --with-docker,
		i.e. whether the service user is in the docker group. When false the
		Docker page renders an explanatory message instead of failing with a
		permission error that looks like a bug.
	*/
	DockerEnabled bool `json:"docker_enabled"`
}

func (c *config) sessionTTL() time.Duration {
	if c.SessionTTLMinutes <= 0 {
		return defaultSessionTTL
	}
	return time.Duration(c.SessionTTLMinutes) * time.Minute
}

/*
loadConfig reads and validates the config file. A missing or malformed file
is fatal rather than something to paper over with defaults: without a
password hash there is no way to authenticate, and starting an unprotected
service-control panel because its config was unreadable is precisely the
failure this whole change exists to prevent.
*/
func loadConfig(path string) (*config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}

	var cfg config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}

	if cfg.ListenAddr == "" {
		cfg.ListenAddr = defaultListenAddr
	}

	if cfg.PasswordHash == "" {
		return nil, fmt.Errorf("config %s has no password_hash: run install.sh to set one", path)
	}
	// Fail at startup rather than on the first login attempt, when the admin
	// is least able to tell a bad config from a wrong password.
	if _, err := parsePasswordHash(cfg.PasswordHash); err != nil {
		return nil, fmt.Errorf("config %s has an unusable password_hash: %w", path, err)
	}

	return &cfg, nil
}
