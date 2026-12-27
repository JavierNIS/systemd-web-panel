package main

/*
End-to-end HTTP tests against the real handler tree from routes(), so the
middleware order (CSRF -> auth -> handler) is exercised rather than assumed.

These replace a pile of manual curl invocations. The behaviours asserted
here are the ones that would silently turn the panel into an unauthenticated
service-control endpoint if they regressed, which is exactly the class of
mistake nobody notices by clicking around: the panel keeps working perfectly
for a logged-in admin either way.
*/

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testPassword = "correct-horse-battery"

// newTestServer starts the full routing tree on a random port. The returned
// client does not follow redirects, because the redirects themselves are
// what most of these tests assert on.
func newTestServer(t *testing.T) (*httptest.Server, *http.Client) {
	t.Helper()

	app := newTestApp(t, testPassword)
	server := httptest.NewServer(app.routes())
	t.Cleanup(server.Close)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return server, client
}

// login performs a real login and returns the session cookie.
func login(t *testing.T, server *httptest.Server, client *http.Client, password string) *http.Cookie {
	t.Helper()

	resp, err := client.PostForm(server.URL+"/login", url.Values{"password": {password}})
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	defer resp.Body.Close()

	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookieName && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatalf("login did not set a %s cookie (status %d)", sessionCookieName, resp.StatusCode)
	return nil
}

/* ------------------------------------------------------------------ */
/* Gating                                                               */
/* ------------------------------------------------------------------ */

// Every protected page must redirect an anonymous browser to the login form.
// A new route added to the protected mux inherits this automatically; one
// added to the public mux by mistake would fail here.
func TestProtectedPagesRedirectAnonymous(t *testing.T) {
	server, client := newTestServer(t)

	for _, path := range []string{"/", "/list/services/", "/list/containers/"} {
		t.Run(path, func(t *testing.T) {
			resp, err := client.Get(server.URL + path)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusSeeOther {
				t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, http.StatusSeeOther)
			}
			if loc := resp.Header.Get("Location"); loc != "/login" {
				t.Errorf("GET %s redirected to %q, want /login", path, loc)
			}
		})
	}
}

func TestLoginPageIsPublic(t *testing.T) {
	server, client := newTestServer(t)

	resp, err := client.Get(server.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login = %d, want 200", resp.StatusCode)
	}

	body := readBody(t, resp)
	if !strings.Contains(body, `name="password"`) {
		t.Error("login page has no password field")
	}
	// The logout control must not appear here: base.tmpl.html declares an
	// empty "nav" block that only authenticated pages override.
	if strings.Contains(body, "logout-button") {
		t.Error("login page renders a logout button")
	}
}

/*
Service actions are fetch() calls whose response body is injected into the
page. An unauthenticated one must get a 401 and a small fragment, never a
redirect, which the JS would splice into a table cell as a whole login page.
*/
func TestUnauthenticatedActionGets401Fragment(t *testing.T) {
	server, client := newTestServer(t)

	resp, err := client.Post(server.URL+"/services/nginx.service/stop/", "", nil)
	if err != nil {
		t.Fatalf("POST action: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}

	body := readBody(t, resp)
	if strings.Contains(body, "<html") {
		t.Error("responded with a full page; the fetch() caller expects a fragment")
	}
	if !strings.Contains(body, "action-result") {
		t.Errorf("body %q is not an actionResult fragment", body)
	}
}

/* ------------------------------------------------------------------ */
/* Login                                                                */
/* ------------------------------------------------------------------ */

func TestLoginRejectsWrongPassword(t *testing.T) {
	server, client := newTestServer(t)

	resp, err := client.PostForm(server.URL+"/login", url.Values{"password": {"wrong"}})
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookieName && cookie.Value != "" {
			t.Fatal("a failed login issued a session cookie")
		}
	}
}

/*
The failure message must not distinguish between causes. There is only one
account here so there is no user to enumerate, but a message that varied
between "no such user" and "wrong password" is the habit worth not forming.
*/
func TestLoginFailureMessageIsVague(t *testing.T) {
	server, client := newTestServer(t)

	resp, err := client.PostForm(server.URL+"/login", url.Values{"password": {"wrong"}})
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	defer resp.Body.Close()

	body := strings.ToLower(readBody(t, resp))
	for _, leak := range []string{"no such user", "unknown user", "wrong password", "incorrect password"} {
		if strings.Contains(body, leak) {
			t.Errorf("login failure page leaks %q", leak)
		}
	}
}

/*
Overlapping attempts must be refused without checking the password, even a
correct one. Otherwise parallel requests would share a single throttle delay
and the limit on guesses would not hold.
*/
func TestOverlappingLoginIsRefused(t *testing.T) {
	app := newTestApp(t, testPassword)
	server := httptest.NewServer(app.routes())
	t.Cleanup(server.Close)

	const key = "127.0.0.1"
	if !app.throttle.begin(key) {
		t.Fatal("could not claim the login slot")
	}

	resp, err := server.Client().PostForm(server.URL+"/login", url.Values{"password": {testPassword}})
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusTooManyRequests)
	}
	if len(resp.Cookies()) != 0 {
		t.Error("a refused attempt set a cookie")
	}

	app.throttle.end(key)
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	login(t, server, client, testPassword)
}

func TestSuccessfulLoginGrantsAccess(t *testing.T) {
	server, client := newTestServer(t)
	cookie := login(t, server, client, testPassword)

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/", nil)
	req.AddCookie(cookie)

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET / with a session = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(readBody(t, resp), "logout-button") {
		t.Error("authenticated page has no logout control, making logout unreachable")
	}
}

/*
The cookie attributes are the security properties. Losing HttpOnly turns any
XSS into session theft; losing SameSite=Strict re-opens the CSRF hole that
CrossOriginProtection is the second layer against.
*/
func TestSessionCookieAttributes(t *testing.T) {
	server, client := newTestServer(t)
	cookie := login(t, server, client, testPassword)

	if !cookie.HttpOnly {
		t.Error("session cookie is not HttpOnly; page JavaScript can read the token")
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite = %v, want Strict", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("Path = %q, want /", cookie.Path)
	}
	// Secure tracks config.SecureCookie, false in these tests. Setting it
	// while serving plain HTTP would stop the browser returning the cookie.
	if cookie.Secure {
		t.Error("Secure is set even though secure_cookie is false")
	}
}

/* ------------------------------------------------------------------ */
/* Logout                                                               */
/* ------------------------------------------------------------------ */

/*
Logout has to revoke server-side, not merely clear the cookie. A token
copied out of the browser before logging out must stop working, otherwise
"log out" means nothing to anyone who already holds the token.
*/
func TestLogoutRevokesTokenServerSide(t *testing.T) {
	server, client := newTestServer(t)
	cookie := login(t, server, client, testPassword)

	logoutReq, _ := http.NewRequest(http.MethodPost, server.URL+"/logout/", nil)
	logoutReq.AddCookie(cookie)
	logoutResp, err := client.Do(logoutReq)
	if err != nil {
		t.Fatalf("POST /logout/: %v", err)
	}
	logoutResp.Body.Close()

	// Replay the captured token, as an attacker holding a stolen copy would.
	replay, _ := http.NewRequest(http.MethodGet, server.URL+"/", nil)
	replay.AddCookie(cookie)
	resp, err := client.Do(replay)
	if err != nil {
		t.Fatalf("replay GET /: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("replayed token after logout = %d, want a redirect to /login", resp.StatusCode)
	}
}

/* ------------------------------------------------------------------ */
/* CSRF                                                                 */
/* ------------------------------------------------------------------ */

/*
The scenario: an admin is logged in and visits a hostile page that
auto-submits a form at the panel. SameSite=Strict means a real browser
would not attach the cookie at all; this test sends it anyway, to prove the
server-side layer rejects the request on its own.
*/
func TestCrossSiteActionIsRejected(t *testing.T) {
	server, client := newTestServer(t)
	cookie := login(t, server, client, testPassword)

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/services/nginx.service/stop/", nil)
	req.AddCookie(cookie)
	req.Header.Set("Sec-Fetch-Site", "cross-site")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("cross-site POST: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site POST = %d, want 403", resp.StatusCode)
	}
}

func TestCrossSiteLoginIsRejected(t *testing.T) {
	server, client := newTestServer(t)

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/login",
		strings.NewReader(url.Values{"password": {testPassword}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("cross-site login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site login = %d, want 403", resp.StatusCode)
	}
}

// Reading a page cross-site stays allowed: GET is a safe method, and the
// session cookie is what actually gates the content.
func TestCrossSiteGetIsAllowed(t *testing.T) {
	server, client := newTestServer(t)

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/login", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("cross-site GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("cross-site GET /login = %d, want 200", resp.StatusCode)
	}
}

/* ------------------------------------------------------------------ */
/* Containers page                                                      */
/* ------------------------------------------------------------------ */

// getContainersPage logs in to app and returns the containers page.
func getContainersPage(t *testing.T, app *application) (int, string) {
	t.Helper()

	server := httptest.NewServer(app.routes())
	t.Cleanup(server.Close)
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/list/containers/", nil)
	req.AddCookie(login(t, server, client, testPassword))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /list/containers/: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readBody(t, resp)
}

// fakeDocker puts a docker executable that runs script first in PATH, so the
// tests do not depend on Docker being installed or running.
func fakeDocker(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("writing fake docker: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// With docker_enabled off the page has to say so and must not run docker,
// which would fail for a service user outside the docker group.
func TestContainersPageWhenDockerIsOff(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "docker-was-run")
	fakeDocker(t, "touch '"+marker+"'\n")

	status, body := getContainersPage(t, newTestApp(t, testPassword))

	if status != http.StatusOK {
		t.Errorf("status = %d, want 200", status)
	}
	if !strings.Contains(body, "Docker support is off") {
		t.Error("page does not say that Docker support is off")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("docker was run even though docker_enabled is false")
	}
}

func TestContainersPageListsContainers(t *testing.T) {
	fakeDocker(t, `echo '{"Names":"web","Image":"nginx:1","Status":"Up 3 hours","Ports":"80/tcp","State":"running"}'
echo '{"Names":"job","Image":"busybox","Status":"Exited (137) 2 minutes ago","Ports":"","State":"exited"}'
`)
	app := newTestApp(t, testPassword)
	app.config.DockerEnabled = true

	status, body := getContainersPage(t, app)

	if status != http.StatusOK {
		t.Errorf("status = %d, want 200", status)
	}
	for _, want := range []string{"nginx:1", "led-active", "busybox", "led-failed"} {
		if !strings.Contains(body, want) {
			t.Errorf("page does not contain %q", want)
		}
	}
}

func TestContainersPageWhenDockerFails(t *testing.T) {
	fakeDocker(t, "exit 1\n")
	app := newTestApp(t, testPassword)
	app.config.DockerEnabled = true

	if status, _ := getContainersPage(t, app); status != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", status)
	}
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return string(body)
}
