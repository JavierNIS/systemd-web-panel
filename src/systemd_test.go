package main

import (
	"strings"
	"testing"

	godbus "github.com/godbus/dbus/v5"
)

/*
Unit names arrive from the URL path, so they are attacker-controlled. They
no longer reach an argv (the D-Bus call takes them as a typed string), but
install.sh interpolates the same shape into a polkit JavaScript rule, so the
two validators are deliberately kept identical - a name accepted here that
the installer would reject, or vice versa, is a bug in one of them.
*/
func TestIsValidUnitName(t *testing.T) {
	valid := []string{
		"nginx.service",
		"docker.service",
		"getty@tty1.service",       // template instance
		"systemd-journald.service", // hyphen
		"dbus_test.service",        // underscore
		"foo.bar.service",          // dots
	}
	for _, name := range valid {
		t.Run("valid/"+name, func(t *testing.T) {
			if !isValidUnitName(name) {
				t.Errorf("rejected the legitimate unit name %q", name)
			}
		})
	}

	invalid := map[string]string{
		"empty":            "",
		"no suffix":        "nginx",
		"wrong unit type":  "nginx.socket",
		"timer":            "backup.timer",
		"flag lookalike":   "--now",
		"path traversal":   "../../etc/passwd.service",
		"absolute path":    "/etc/systemd/system/x.service",
		"shell expansion":  "$(id).service",
		"backtick":         "`id`.service",
		"semicolon":        "a.service;b.service",
		"space":            "my service.service",
		"newline injected": "nginx.service\nevil.service",
		// These matter because install.sh writes unit names into a
		// JavaScript array; a quote or bracket that survived validation
		// could close the string and rewrite the polkit rule.
		"js string break": `a.service"; polkit.log("x"); //`,
		"js array break":  `"]; return polkit.Result.YES; //`,
	}
	for name, probe := range invalid {
		t.Run("invalid/"+name, func(t *testing.T) {
			if isValidUnitName(probe) {
				t.Errorf("accepted %q, which is not a plain .service unit name", probe)
			}
		})
	}
}

/*
A polkit refusal is the single most likely failure on a fresh install, and
it means something specific and actionable: the install step that grants
the service user permission did not happen. It must not be flattened into a
generic "failed", which would send an admin looking at the unit instead.
*/
func TestDescribeSystemdError(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		contains string
	}{
		{
			name:     "interactive auth required",
			err:      godbus.Error{Name: "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired"},
			contains: "Not authorized",
		},
		{
			name:     "access denied",
			err:      godbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied"},
			contains: "Not authorized",
		},
		{
			name:     "no such unit",
			err:      godbus.Error{Name: "org.freedesktop.systemd1.NoSuchUnit"},
			contains: "No such unit",
		},
		{
			name:     "unrecognised dbus error",
			err:      godbus.Error{Name: "org.freedesktop.DBus.Error.Failed"},
			contains: "Failed to",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeSystemdError("stop", "nginx.service", tc.err)
			if !strings.Contains(got, tc.contains) {
				t.Errorf("message %q does not contain %q", got, tc.contains)
			}
			// Whatever the cause, the message has to name the unit, the UI
			// renders it next to a row the admin has to identify.
			if !strings.Contains(got, "nginx.service") {
				t.Errorf("message %q does not name the unit", got)
			}
		})
	}
}

// An authorization failure must never be reported as success, and the
// polkit hint must not leak into unrelated errors.
func TestDescribeSystemdErrorOnNonDBusError(t *testing.T) {
	got := describeSystemdError("start", "nginx.service", errPlain{})
	if strings.Contains(got, "polkit") {
		t.Errorf("a non-D-Bus error produced a polkit-specific message: %q", got)
	}
}

type errPlain struct{}

func (errPlain) Error() string { return "connection refused" }

/*
The LED vocabulary is a three-state reduction of systemd's larger state
machine. Transitional states specifically must not be reported as active:
showing a green dot for a unit that is still starting (or already stopping)
would tell the admin the opposite of what is happening.
*/
func TestClassifyServiceState(t *testing.T) {
	cases := map[string]string{
		"active":       "active",
		"failed":       "failed",
		"inactive":     "inactive",
		"activating":   "inactive",
		"deactivating": "inactive",
		"reloading":    "inactive",
		"":             "inactive",
		"nonsense":     "inactive",
	}
	for state, want := range cases {
		if got := classifyServiceState(state); got != want {
			t.Errorf("classifyServiceState(%q) = %q, want %q", state, got, want)
		}
	}
}

func TestClassifyContainerState(t *testing.T) {
	cases := []struct {
		state, status, want string
	}{
		{"running", "Up 3 hours", "active"},
		{"dead", "Dead", "failed"},
		// A non-zero exit code is a failure; a clean exit is not.
		{"exited", "Exited (137) 2 minutes ago", "failed"},
		{"exited", "Exited (1) 5 seconds ago", "failed"},
		{"exited", "Exited (0) 5 seconds ago", "inactive"},
		{"paused", "Paused", "inactive"},
		{"restarting", "Restarting (1)", "inactive"},
		{"created", "Created", "inactive"},
	}
	for _, tc := range cases {
		if got := classifyContainerState(tc.state, tc.status); got != tc.want {
			t.Errorf("classifyContainerState(%q, %q) = %q, want %q",
				tc.state, tc.status, got, tc.want)
		}
	}
}
