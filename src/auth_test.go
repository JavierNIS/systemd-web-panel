package main

import (
	"strings"
	"testing"
	"time"
)

/* ------------------------------------------------------------------ */
/* Password hashing                                                     */
/* ------------------------------------------------------------------ */

func TestPasswordRoundTrip(t *testing.T) {
	const password = "correct-horse-battery"

	record, err := hashPassword(password)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}

	if !verifyPassword(record, password) {
		t.Error("correct password was rejected")
	}
	if verifyPassword(record, password+"x") {
		t.Error("wrong password was accepted")
	}
	if verifyPassword(record, "") {
		t.Error("empty password was accepted")
	}
}

/*
Two hashes of the same password must differ. If they did not, the salt
would not be doing its job: identical hashes would reveal that two accounts
share a password, and one precomputed table would crack every install.
*/
func TestPasswordHashesAreSalted(t *testing.T) {
	const password = "same-password"

	first, err := hashPassword(password)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	second, err := hashPassword(password)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}

	if first == second {
		t.Fatal("hashing the same password twice produced identical records; salt is not random")
	}

	// Both must still verify, a unique salt is useless if it breaks login.
	if !verifyPassword(first, password) || !verifyPassword(second, password) {
		t.Error("independently salted records did not both verify")
	}
}

func TestParsePasswordHashRejectsMalformed(t *testing.T) {
	valid, err := hashPassword("whatever")
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	parts := strings.Split(valid, "$")

	cases := map[string]string{
		"empty":               "",
		"not a record":        "hunter2",
		"too few fields":      "pbkdf2$sha256$600000$c2FsdA",
		"too many fields":     valid + "$extra",
		"unknown kdf":         "scrypt$sha256$" + strings.Join(parts[2:], "$"),
		"unknown hash":        "pbkdf2$md5$" + strings.Join(parts[2:], "$"),
		"non-numeric iters":   "pbkdf2$sha256$many$" + parts[3] + "$" + parts[4],
		"zero iterations":     "pbkdf2$sha256$0$" + parts[3] + "$" + parts[4],
		"negative iterations": "pbkdf2$sha256$-1$" + parts[3] + "$" + parts[4],
		"corrupt salt base64": "pbkdf2$sha256$600000$!!!!$" + parts[4],
		"corrupt key base64":  "pbkdf2$sha256$600000$" + parts[3] + "$!!!!",
	}

	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parsePasswordHash(record); err == nil {
				t.Errorf("parsePasswordHash(%q) accepted a malformed record", record)
			}
			// A record that cannot be parsed must never authenticate anyone,
			// whatever is submitted against it.
			if verifyPassword(record, "whatever") {
				t.Error("a malformed record authenticated a login")
			}
		})
	}
}

/*
The stored iteration count must actually be honoured rather than assumed,
otherwise raising pbkdf2Iterations in a future build would lock every
existing user out of their own panel.
*/
func TestVerifyUsesStoredIterationCount(t *testing.T) {
	cheap := testPasswordHash(t, "portable")

	parsed, err := parsePasswordHash(cheap)
	if err != nil {
		t.Fatalf("parsePasswordHash: %v", err)
	}
	if parsed.iterations == pbkdf2Iterations {
		t.Fatal("test fixture must use a different iteration count than production")
	}

	if !verifyPassword(cheap, "portable") {
		t.Error("record with a non-default iteration count failed to verify")
	}
}

/* ------------------------------------------------------------------ */
/* Sessions                                                             */
/* ------------------------------------------------------------------ */

func TestSessionLifecycle(t *testing.T) {
	store := newSessionStore(time.Hour)

	token, err := store.issue()
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if token == "" {
		t.Fatal("issued an empty token")
	}
	if !store.valid(token) {
		t.Error("freshly issued token was rejected")
	}

	store.revoke(token)
	if store.valid(token) {
		t.Error("revoked token still validates")
	}
}

func TestSessionTokensAreUnique(t *testing.T) {
	store := newSessionStore(time.Hour)

	const count = 100
	seen := make(map[string]struct{}, count)
	for range count {
		token, err := store.issue()
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		if _, dup := seen[token]; dup {
			t.Fatal("issued a duplicate session token")
		}
		seen[token] = struct{}{}
	}
}

func TestSessionExpires(t *testing.T) {
	// Negative TTL: issued already expired, so the expiry path is exercised
	// without the test having to sleep.
	store := newSessionStore(-time.Second)

	token, err := store.issue()
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if store.valid(token) {
		t.Error("an expired token validated")
	}
}

func TestUnknownTokenIsRejected(t *testing.T) {
	store := newSessionStore(time.Hour)
	for _, token := range []string{"", "not-a-token", strings.Repeat("a", 43)} {
		if store.valid(token) {
			t.Errorf("unknown token %q validated", token)
		}
	}
}

/*
Concurrency check: the store is reached from every request goroutine, so a
missing lock here would be a data race rather than a visible bug. Run with
-race for this to mean anything.
*/
func TestSessionStoreConcurrentAccess(t *testing.T) {
	store := newSessionStore(time.Hour)

	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 50 {
				token, err := store.issue()
				if err != nil {
					continue
				}
				store.valid(token)
				store.revoke(token)
			}
		}()
	}
	for range 8 {
		<-done
	}
}

/* ------------------------------------------------------------------ */
/* Login throttle                                                       */
/* ------------------------------------------------------------------ */

func TestThrottleAllowsGraceAttempts(t *testing.T) {
	throttle := newLoginThrottle()
	const key = "10.0.0.1"

	for i := range throttleGraceAttempts {
		if delay := throttle.delayFor(key); delay != 0 {
			t.Errorf("attempt %d was delayed by %v before the grace allowance was used up", i+1, delay)
		}
		throttle.recordFailure(key)
	}
}

func TestThrottleBacksOffAndCaps(t *testing.T) {
	throttle := newLoginThrottle()
	const key = "10.0.0.2"

	for range throttleGraceAttempts {
		throttle.recordFailure(key)
	}

	previous := time.Duration(0)
	for range 20 {
		throttle.recordFailure(key)
		delay := throttle.delayFor(key)

		if delay < previous {
			t.Fatalf("delay went backwards: %v then %v", previous, delay)
		}
		if delay > throttleMaxDelay {
			t.Fatalf("delay %v exceeded the cap of %v", delay, throttleMaxDelay)
		}
		previous = delay
	}

	if previous != throttleMaxDelay {
		t.Errorf("sustained failures settled at %v, expected the cap %v", previous, throttleMaxDelay)
	}
}

/*
A successful login has to clear the counter. Without this an admin who
mistyped a few times would stay penalised for the rest of the window even
after getting it right.
*/
func TestThrottleResetsOnSuccess(t *testing.T) {
	throttle := newLoginThrottle()
	const key = "10.0.0.3"

	for range throttleGraceAttempts + 4 {
		throttle.recordFailure(key)
	}
	if throttle.delayFor(key) == 0 {
		t.Fatal("expected a delay after repeated failures")
	}

	throttle.reset(key)
	if delay := throttle.delayFor(key); delay != 0 {
		t.Errorf("after reset the delay was %v, expected 0", delay)
	}
}

// Only one attempt per address may be in progress, and finishing it frees the
// slot for the next one.
func TestThrottleAllowsOneAttemptAtATime(t *testing.T) {
	throttle := newLoginThrottle()

	if !throttle.begin("10.0.0.6") {
		t.Fatal("the first attempt was refused")
	}
	if throttle.begin("10.0.0.6") {
		t.Error("a second attempt was accepted while the first was in progress")
	}
	if !throttle.begin("10.0.0.7") {
		t.Error("an unrelated address was refused")
	}

	throttle.end("10.0.0.6")
	if !throttle.begin("10.0.0.6") {
		t.Error("the slot was not freed after the attempt ended")
	}
}

// Failures must be tracked per address, so one noisy client cannot slow
// down an admin logging in from somewhere else.
func TestThrottleIsPerKey(t *testing.T) {
	throttle := newLoginThrottle()

	for range throttleGraceAttempts + 4 {
		throttle.recordFailure("10.0.0.4")
	}

	if throttle.delayFor("10.0.0.4") == 0 {
		t.Error("the failing address was not throttled")
	}
	if delay := throttle.delayFor("10.0.0.5"); delay != 0 {
		t.Errorf("an unrelated address was delayed by %v", delay)
	}
}
