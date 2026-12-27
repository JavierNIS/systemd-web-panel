package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// sessionSweepInterval is how often expired sessions are purged from memory.
// It has nothing to do with when a session stops being accepted, that is
// checked on every request, only with reclaiming the map entries.
const sessionSweepInterval = 10 * time.Minute

func main() {
	configPath := flag.String("config", defaultConfigPath, "path to the JSON config file")
	hashPassword := flag.Bool("hash-password", false,
		"read a password from stdin, print a hash record for config.json, and exit")
	flag.Parse()

	if *hashPassword {
		runHashPassword()
		return
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}

	templates, err := newTemplateCache()
	if err != nil {
		// Fatal is fine right here, unlike inside a request handler: if the
		// templates don't even parse, the server has nothing to serve at all.
		log.Fatal(err)
	}

	/*
		Connecting to the bus at startup rather than lazily means a host where
		the panel cannot talk to systemd at all fails immediately and visibly,
		instead of looking healthy until someone clicks a button. The client
		reconnects on its own afterwards if the bus drops.
	*/
	systemd, err := newSystemdClient(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer systemd.Close()

	sessions := newSessionStore(cfg.sessionTTL())
	go sessions.sweep(sessionSweepInterval)

	app := &application{
		templates: templates,
		systemd:   systemd,
		config:    cfg,
		sessions:  sessions,
		throttle:  newLoginThrottle(),
	}

	server := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: app.routes(),
		// Without these a client that sends its request one byte at a time,
		// or never finishes it, holds a connection open forever.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// Longer than jobTimeout, so a slow start or stop still gets to
		// report its own timeout instead of a dropped connection.
		WriteTimeout: jobTimeout + 10*time.Second,
		IdleTimeout:  2 * time.Minute,
	}

	log.Printf("starting server on %s", cfg.ListenAddr)
	if err := server.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

/*
routes builds the handler tree.

There are two muxes rather than one because authentication is enforced by
position, not by a check inside each handler: everything registered on the
protected mux is gated, so adding a new page later cannot accidentally ship
without auth by forgetting a line. The only things reachable without a
session are the login form and the static assets.

The whole tree is then wrapped in CrossOriginProtection, which rejects
state-changing requests that a browser reports as cross-site. That overlaps
with SameSite=Strict on the session cookie on purpose: one is enforced by
the browser withholding the cookie, the other by this server refusing the
request, so a mistake in either one alone does not leave the panel open.
*/
func (app *application) routes() http.Handler {
	protected := http.NewServeMux()
	protected.HandleFunc("GET /{$}", app.home)
	protected.HandleFunc("GET /list/services/{$}", app.listServices)
	protected.HandleFunc("GET /list/containers/{$}", app.listContainers)

	// Service actions: {name} is a single path segment, read via r.PathValue("name").
	protected.HandleFunc("POST /services/{name}/stop/{$}", app.stopService)
	protected.HandleFunc("POST /services/{name}/start/{$}", app.startService)
	protected.HandleFunc("POST /services/{name}/reload/{$}", app.reloadService)
	protected.HandleFunc("POST /logout/{$}", app.logout)

	public := http.NewServeMux()

	// Static assets stay public: they are the stylesheet the login page
	// itself needs, and gating them would only mean an unstyled login form.
	fileServer := http.FileServer(http.Dir("./ui/static"))
	public.Handle("GET /static/", http.StripPrefix("/static", fileServer))

	public.HandleFunc("GET /login/{$}", app.loginForm)
	public.HandleFunc("POST /login/{$}", app.login)
	// Accept the slashless form too: /login is what a human types and what
	// the redirects in auth.go point at, and ServeMux's automatic redirect
	// would turn the POST into a GET.
	public.HandleFunc("GET /login", app.loginForm)
	public.HandleFunc("POST /login", app.login)

	public.Handle("/", app.requireAuth(protected))

	return http.NewCrossOriginProtection().Handler(public)
}

/*
runHashPassword implements -hash-password, which exists so install.sh can
produce a config file without reimplementing PBKDF2 in shell or depending
on openssl/python being present.

The password is read from stdin rather than an argument: an argument would
be visible in ps output and in the shell history of whoever ran it.
*/
func runHashPassword() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		log.Fatal("hash-password: no password on stdin")
	}
	password := strings.TrimRight(scanner.Text(), "\r\n")

	if password == "" {
		log.Fatal("hash-password: empty password")
	}

	record, err := hashPassword(password)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(record)
}
