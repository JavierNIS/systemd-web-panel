package main

/*
All systemd interaction goes through this file, over D-Bus rather than by
shelling out to systemctl.

systemctl is itself just a D-Bus client: it sends a method call to PID 1,
which asks polkit whether the caller may run org.freedesktop.systemd1.manage-units.
Talking to the bus directly removes the middleman, and with it a whole class of problems.
Parsing human-readable output, guessing at exit codes, and worrying about
a unit name being read as a flag (see the note on isValidUnitName).

It also gives us a real answer instead of a guess: StartUnit and friends
only enqueue a job, and the channel passed to them reports how that job
actually finished ("done", "failed", "timeout"...). systemctl returning 0
only ever meant "the job was accepted".
*/

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	systemddbus "github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"
)

// jobTimeout bounds how long we wait for systemd to finish a start/stop/reload
// job. Without it a unit whose ExecStart hangs would block the HTTP handler
// (and its goroutine) indefinitely.
const jobTimeout = 30 * time.Second

/*
systemdClient owns a single connection to the system bus, shared by every
request. Opening a connection per request would work, but each one costs a
bus handshake and systemd tracks them, a busy panel would churn through
them for no reason.

The mutex guards reconnection, not the calls themselves: the underlying
Conn is safe for concurrent use, but two requests noticing a dropped
connection at the same time must not both try to replace it.
*/
type systemdClient struct {
	mu   sync.Mutex
	conn *systemddbus.Conn
}

func newSystemdClient(ctx context.Context) (*systemdClient, error) {
	conn, err := systemddbus.NewSystemConnectionContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("connecting to systemd over the system bus: %w", err)
	}
	return &systemdClient{conn: conn}, nil
}

/*
connection returns a live connection, reopening it if the previous one
dropped. The bus can go away while the panel keeps running (a systemd
re-exec during an upgrade, for instance), and a panel that needs a restart
to recover from that would be a poor tool for managing a remote box.
*/
func (s *systemdClient) connection(ctx context.Context) (*systemddbus.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.conn != nil && s.conn.Connected() {
		return s.conn, nil
	}

	if s.conn != nil {
		s.conn.Close()
	}

	conn, err := systemddbus.NewSystemConnectionContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("reconnecting to systemd: %w", err)
	}
	s.conn = conn
	return s.conn, nil
}

func (s *systemdClient) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
}

/*
isValidUnitName keeps the shape check that existed when this code shelled
out to systemctl, though the original reason is gone: a unit name is now a
typed string argument in a D-Bus method call, never a word in an argv, so
a name like "--now" cannot be reinterpreted as a flag.

It stays because it is still a cheap way to reject nonsense before it
reaches the bus, and because it keeps the panel scoped to .service units -
the UI has no vocabulary for timers, sockets or mounts, so accepting them
here would only produce confusing results.
*/
func isValidUnitName(name string) bool {
	return unitNameRe.MatchString(name)
}

var actionPastTense = map[string]string{
	"start":  "started",
	"stop":   "stopped",
	"reload": "reloaded",
}

/*
runUnitAction enqueues action on a unit and waits for the resulting job to
finish, turning the outcome into a short user-facing ActionResult. Like the
runSystemctl it replaces, it deliberately never returns a Go error: every
case (bad name, no bus, refused by polkit, job failed) is a result the
caller renders inline, success or not.

The "replace" mode is what systemctl itself uses: if a conflicting job is
already queued for this unit, ours takes its place rather than failing.
*/
func (s *systemdClient) runUnitAction(
	ctx context.Context,
	action string,
	name string) ActionResult {

	if !isValidUnitName(name) {
		return ActionResult{Success: false, Message: "Invalid service name: " + name}
	}

	conn, err := s.connection(ctx)
	if err != nil {
		log.Println("runUnitAction: systemd connection failed:", action, name, err)
		return ActionResult{Success: false, Message: "Cannot reach systemd on this host."}
	}

	//We prepare a context for the action, then defer in case we have to bail out
	ctx, cancel := context.WithTimeout(ctx, jobTimeout)
	defer cancel()

	// Buffered: systemd delivers the job result whether or not we are still
	// reading. An unbuffered channel would leak the sending goroutine if we
	// returned early on timeout.
	done := make(chan string, 1)

	switch action {
	case "start":
		_, err = conn.StartUnitContext(ctx, name, "replace", done)
	case "stop":
		_, err = conn.StopUnitContext(ctx, name, "replace", done)
	case "reload":
		_, err = conn.ReloadUnitContext(ctx, name, "replace", done)
	default:
		// Unreachable: action is a literal baked into the three wrapper
		// handlers, never read from the request.
		return ActionResult{Success: false, Message: "Unsupported action: " + action}
	}

	if err != nil {
		log.Println("runUnitAction: job rejected:", action, name, err)
		return ActionResult{Success: false, Message: describeSystemdError(action, name, err)}
	}

	select {
	case result := <-done:
		if result != "done" {
			log.Println("runUnitAction: job did not succeed:", action, name, result)
			return ActionResult{
				Success: false,
				Message: fmt.Sprintf("Could not %s %s: the job %s.", action, name, result),
			}
		}
	case <-ctx.Done():
		log.Println("runUnitAction: job timed out:", action, name)
		return ActionResult{
			Success: false,
			Message: fmt.Sprintf("Timed out waiting for %s to %s.", name, action),
		}
	}

	return ActionResult{Success: true, Message: "Service " + name + " " + actionPastTense[action] + "."}
}

/*
describeSystemdError turns a D-Bus error into something worth showing a
user. The case worth singling out is polkit refusing the call: that is not
a bug in the panel or a broken unit, it means the install step that grants
the service user permission over this unit did not happen (or the unit is
outside the configured whitelist). Reporting that as a generic failure
would send the admin looking in entirely the wrong place.
*/
func describeSystemdError(action, name string, err error) string {
	// go-systemd surfaces the wire error unchanged, so what we get back is a
	// godbus.Error carrying the well-known name systemd (or polkit, through
	// it) replied with.
	if dbusErr, ok := errors.AsType[godbus.Error](err); ok {
		switch dbusErr.Name {
		case "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired",
			"org.freedesktop.DBus.Error.AccessDenied":
			/*
				Deliberately vague about which of the two causes it is,
				because we genuinely cannot tell them apart here: polkit
				authorizes before systemd resolves the unit name, so a unit
				that does not exist is refused with the same AccessDenied as
				one that exists but is out of scope. (That ordering is also
				why the NoSuchUnit case below only becomes reachable once the
				rule is in place.)
			*/
			return fmt.Sprintf(
				"Not authorized to %s %s. Either install.sh has not been run on this host, "+
					"or its polkit rule does not cover this unit.",
				action, name)
		case "org.freedesktop.systemd1.NoSuchUnit":
			return fmt.Sprintf("No such unit: %s.", name)
		}
	}
	return fmt.Sprintf("Failed to %s %s.", action, name)
}

/*
listServices returns loaded .service units split into active and everything
else, matching the two tables the services page renders.

Listing needs no privileges, reading unit state is unrestricted on a
default polkit configuration, so this works even on an install where the
polkit rule was never applied. Only the start/stop/reload calls will fail
there, which is the more useful failure mode: the admin sees the panel
populate and gets a precise error on the first action.
*/
func (s *systemdClient) listServices(
	ctx context.Context) (active []Service, inactive []Service, err error) {
	conn, err := s.connection(ctx)
	if err != nil {
		return nil, nil, err
	}

	units, err := conn.ListUnitsByPatternsContext(ctx, nil, []string{"*.service"})
	if err != nil {
		return nil, nil, fmt.Errorf("listing units: %w", err)
	}

	for _, u := range units {
		service := Service{
			Name:   u.Name,
			Load:   u.LoadState,
			Active: u.ActiveState,
			Sub:    u.SubState,
			Desc:   u.Description,
			Led:    classifyServiceState(u.ActiveState),
		}
		if u.ActiveState == "active" {
			active = append(active, service)
		} else {
			inactive = append(inactive, service)
		}
	}

	return active, inactive, nil
}
