package main

/*
Password storage, sessions, and the middleware that gates every page.

The model is deliberately small: one admin account, a password hash in the
config file, and an opaque session token in a cookie. There are no users to
enumerate and no roles to check, so most of what a general auth library
does would be dead weight here.

Worth being clear about what a session cookie is: a *bearer* credential.
Possession is authorization, the token is not bound to a browser, a
machine, or an IP. Whoever presents it is in, without knowing the password.
HttpOnly keeps page JavaScript from reading it; TLS (terminated by whatever
proxy sits in front) is what keeps it off the wire in cleartext.
*/

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "pswp_session"

	/*
		pbkdf2Iterations follows OWASP's current guidance for
		PBKDF2-HMAC-SHA256. The number is stored inside each hash rather than
		assumed at verify time, so raising it here does not invalidate hashes
		produced by an older build, see parsePasswordHash.
	*/
	pbkdf2Iterations = 600000
	pbkdf2SaltLength = 16
	pbkdf2KeyLength  = 32

	sessionTokenBytes = 32
)

/* ------------------------------------------------------------------ */
/* Password hashing                                                     */
/* ------------------------------------------------------------------ */

/*
passwordHash is a parsed PHC-style record:

	pbkdf2$sha256$600000$<salt-b64>$<key-b64>

Everything needed to verify a candidate password travels inside the string
itself. The salt is not a secret, its job is to stop one cracking pass
from covering many hashes and to make precomputed tables useless, so
storing it next to the key costs nothing and means there is no second file
to keep in sync or lose.
*/
type passwordHash struct {
	iterations int
	salt       []byte
	key        []byte
}

/*
Generates a hash from a raw password and stores it as a string in the PHC format.
*/
func hashPassword(password string) (string, error) {
	salt := make([]byte, pbkdf2SaltLength)
	//rand.Read shouldn't return an error in modern systems
	//but we are not going to risk it
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generating salt: %w", err)
	}

	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyLength)
	if err != nil {
		return "", fmt.Errorf("deriving key: %w", err)
	}

	return fmt.Sprintf("pbkdf2$sha256$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

func parsePasswordHash(record string) (*passwordHash, error) {
	parts := strings.Split(record, "$")
	if len(parts) != 5 {
		return nil, errors.New("malformed hash record")
	}
	if parts[0] != "pbkdf2" || parts[1] != "sha256" {
		return nil, fmt.Errorf("unsupported hash scheme %q", parts[0]+"$"+parts[1])
	}

	iterations, err := strconv.Atoi(parts[2])
	if err != nil || iterations < 1 {
		return nil, errors.New("invalid iteration count")
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return nil, errors.New("invalid salt encoding")
	}

	key, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return nil, errors.New("invalid key encoding")
	}

	return &passwordHash{iterations: iterations, salt: salt, key: key}, nil
}

/*
verifyPassword re-derives a key from the candidate using the stored
parameters and compares it against the stored key in constant time. A
byte-by-byte comparison that returned early would leak, through timing, how
much of a guess was correct, enough to recover the key one byte at a time.
*/
func verifyPassword(record, candidate string) bool {
	parsed, err := parsePasswordHash(record)
	if err != nil {
		log.Println("verifyPassword: stored hash is unusable:", err)
		return false
	}

	derived, err := pbkdf2.Key(sha256.New, candidate, parsed.salt, parsed.iterations, len(parsed.key))
	if err != nil {
		log.Println("verifyPassword: key derivation failed:", err)
		return false
	}

	return subtle.ConstantTimeCompare(derived, parsed.key) == 1
}

/* ------------------------------------------------------------------ */
/* Sessions                                                             */
/* ------------------------------------------------------------------ */

/*
sessionStore keeps live tokens in memory. Losing every session on restart
is a deliberate choice, not a limitation worked around: an admin panel that
forgets who was logged in when it restarts is the safer default, and it
avoids persisting bearer tokens to disk where they would outlive the
process that issued them.
*/
type sessionStore struct {
	mu       sync.RWMutex
	sessions map[string]time.Time // token -> expiry
	ttl      time.Duration
}

func newSessionStore(ttl time.Duration) *sessionStore {
	return &sessionStore{
		sessions: make(map[string]time.Time),
		ttl:      ttl,
	}
}

func (s *sessionStore) issue() (string, error) {
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating session token: %w", err)
	}
	// RawURLEncoding: the value ends up in a Set-Cookie header, where "+",
	// "/" and "=" would either need quoting or be silently mangled.
	token := base64.RawURLEncoding.EncodeToString(raw)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[token] = time.Now().Add(s.ttl)
	return token, nil
}

func (s *sessionStore) valid(token string) bool {
	s.mu.RLock()
	expiry, ok := s.sessions[token]
	s.mu.RUnlock()

	if !ok {
		return false
	}
	if time.Now().After(expiry) {
		s.revoke(token)
		return false
	}
	return true
}

func (s *sessionStore) revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

/*
sweep drops expired entries periodically. valid() already refuses expired
tokens, so this is about memory rather than correctness: without it, tokens
from sessions that were never explicitly logged out would accumulate for
the lifetime of the process.
*/
func (s *sessionStore) sweep(interval time.Duration) {
	for range time.Tick(interval) {
		now := time.Now()
		s.mu.Lock()
		for token, expiry := range s.sessions {
			if now.After(expiry) {
				delete(s.sessions, token)
			}
		}
		s.mu.Unlock()
	}
}

/* ------------------------------------------------------------------ */
/* Login throttling                                                     */
/* ------------------------------------------------------------------ */

const (
	throttleGraceAttempts = 3
	throttleMaxDelay      = 5 * time.Second
	throttleWindow        = 15 * time.Minute
)

/*
loginThrottle slows down repeated failed logins from the same address.

It delays rather than locks out, on purpose. A hard lockout on a
single-account panel is a denial-of-service primitive: anyone able to reach
the login form could keep the real admin out indefinitely by failing on
purpose. A growing delay limits how fast passwords can be guessed while
leaving a legitimate admin able to get in, just slowly.

The delay only works if attempts cannot overlap, because a hundred parallel
requests would all wait the same few seconds and then all be checked. So each
address gets one attempt at a time and the rest are refused while it is being
answered. Past the grace allowance and the first doublings, that leaves one
guess every throttleMaxDelay per address.

Caveat worth knowing: the key is the transport-level peer address. Behind a
reverse proxy that is the proxy, so every client collapses into one bucket.
The alternative - trusting X-Forwarded-For - is worse, since an attacker
sets that header freely and would evade throttling entirely. If this ever
needs to be per-client behind a proxy, it has to come with an explicit list
of trusted proxy addresses. Until then, someone hammering the login form
through the same proxy can also get in the way of the admin.
*/
type loginThrottle struct {
	mu       sync.Mutex
	failures map[string]*throttleEntry
	inFlight map[string]bool
}

type throttleEntry struct {
	count int
	last  time.Time
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{
		failures: make(map[string]*throttleEntry),
		inFlight: make(map[string]bool),
	}
}

// begin claims the only login slot of key. It reports false while another
// attempt from the same address holds it. A successful begin must be paired
// with a call to end.
func (t *loginThrottle) begin(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.inFlight[key] {
		return false
	}
	t.inFlight[key] = true
	return true
}

func (t *loginThrottle) end(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.inFlight, key)
}

// delayFor reports how long a login attempt from key should be held before
// it is answered, doubling per failure past the grace allowance.
func (t *loginThrottle) delayFor(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()

	entry, ok := t.failures[key]
	if !ok || time.Since(entry.last) > throttleWindow {
		return 0
	}

	excess := entry.count - throttleGraceAttempts
	if excess <= 0 {
		return 0
	}
	//guard the shift
	excess = min(excess, 10)

	delay := time.Duration(1<<uint(excess-1)) * 100 * time.Millisecond
	return min(delay, throttleMaxDelay)
}

func (t *loginThrottle) recordFailure(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	entry, ok := t.failures[key]
	if !ok || time.Since(entry.last) > throttleWindow {
		t.failures[key] = &throttleEntry{count: 1, last: time.Now()}
		return
	}
	entry.count++
	entry.last = time.Now()
}

func (t *loginThrottle) reset(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.failures, key)
}

// clientKey reduces RemoteAddr to a host, so that a client reconnecting
// from a new ephemeral port is still recognised as the same peer.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

/* ------------------------------------------------------------------ */
/* Middleware and handlers                                              */
/* ------------------------------------------------------------------ */

/*
requireAuth gates everything except the login route and static assets.

The two failure modes are different on purpose. A browser navigating to a
page should land on the login form, so it gets a redirect. But the service
action buttons are fetch() calls that drop the response body straight into
the table; handing those a redirect would splice the entire login page
into a table cell. They get a 401 and a fragment instead, which renders as
a normal inline error.
*/
func (app *application) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err == nil && app.sessions.valid(cookie.Value) {
			next.ServeHTTP(w, r)
			return
		}

		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		// render writes the status itself; writing it here too would emit a
		// second, ignored WriteHeader.
		app.render(w, http.StatusUnauthorized, "actionResult", "actionResult", ActionResult{
			Success: false,
			Message: "Your session has expired. Reload the page and log in again.",
		})
	})
}

func (app *application) loginForm(w http.ResponseWriter, r *http.Request) {
	// Already logged in: no reason to show the form again.
	if cookie, err := r.Cookie(sessionCookieName); err == nil && app.sessions.valid(cookie.Value) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	app.render(w, http.StatusOK, "login", "base", LoginPage{})
}

func (app *application) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		app.render(w, http.StatusBadRequest, "login", "base", LoginPage{Error: "Malformed login request."})
		return
	}

	key := clientKey(r)
	if !app.throttle.begin(key) {
		app.render(w, http.StatusTooManyRequests, "login", "base", LoginPage{
			Error: "Another login attempt is in progress. Try again in a few seconds.",
		})
		return
	}
	defer app.throttle.end(key)

	if delay := app.throttle.delayFor(key); delay > 0 {
		time.Sleep(delay)
	}

	password := r.PostForm.Get("password")
	if !verifyPassword(app.config.PasswordHash, password) {
		app.throttle.recordFailure(key)
		log.Println("login: failed attempt from", key)
		// 401 rather than a redirect so the failure is visible to anything
		// scraping logs or status codes, and so the form can be re-rendered
		// with its message in one response.
		app.render(w, http.StatusUnauthorized, "login", "base", LoginPage{
			Error: "Invalid credentials.",
		})
		return
	}

	token, err := app.sessions.issue()
	if err != nil {
		app.serverError(w, err)
		return
	}
	app.throttle.reset(key)

	app.setSessionCookie(w, token, int(app.config.sessionTTL().Seconds()))

	log.Println("login: successful from", key)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (app *application) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		// Revoke server-side too: clearing only the cookie would leave a
		// still-valid token in the store for anyone who had copied it.
		app.sessions.revoke(cookie.Value)
	}

	// MaxAge < 0 tells the browser to delete the cookie outright.
	app.setSessionCookie(w, "", -1)

	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

/*
setSessionCookie writes the session cookie with the attributes that carry
the security properties. It exists so login and logout cannot drift apart:
a logout that forgot SameSite or Secure would still appear to work, while
quietly clearing a cookie under different rules than the one it replaced.
*/
func (app *application) setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:  sessionCookieName,
		Value: value,
		Path:  "/",
		// HttpOnly: page JavaScript cannot read the token, so an XSS bug
		// cannot exfiltrate it via document.cookie.
		HttpOnly: true,
		/*
			SameSite=Strict: the browser withholds this cookie on any request
			originating from another site. That is what stops a hostile page
			POSTing /services/sshd.service/stop/ through the admin's
			logged-in browser - the request still arrives, but with no
			session attached, so it does nothing.
		*/
		SameSite: http.SameSiteStrictMode,
		// Only meaningful behind a TLS-terminating proxy. Setting it while
		// serving plain HTTP makes the browser refuse to send the cookie
		// back, which looks exactly like a broken login.
		Secure: app.config.SecureCookie,
		MaxAge: maxAge,
	})
}
