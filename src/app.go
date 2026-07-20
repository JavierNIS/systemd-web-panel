package main

import (
	"fmt"
	"html/template"
	"log"
	"net/http"
)

/*
application holds anything handlers need to share. Handlers become methods
on *application instead of package-level functions so they all have access
to it without a global variable.
*/
type application struct {
	templates map[string]*template.Template
	// systemd is a long-lived D-Bus client rather than something built per
	// request: it owns a connection to the system bus and reopens it if the
	// bus goes away. See systemd.go.
	systemd  *systemdClient
	config   *config
	sessions *sessionStore
	throttle *loginThrottle
}

/*
render looks up the cached template set "page" and executes the named
"block" inside it: "base" for a full page (base.tmpl.html wraps title+main),
or a fragment's own define name (e.g. "actionResult") for a standalone
snippet with no base around it.

This replaces the ParseFiles + ExecuteTemplate + error-check block that used
to be repeated in every handler.
@param w  http.ResponseWriter: standard response writer to send HTTP response data
@param status int: HTTP status code (200 OK, 404 Not Found)
@param page string: key used to fetch cached template from map
@param block string: named block within the given template
@param data any: data passed to the template that will be rendered as HTML content
*/
func (app *application) render(
	w http.ResponseWriter,
	status int,
	page string,
	block string,
	data any) {
	ts, ok := app.templates[page]
	if !ok {
		app.serverError(w, fmt.Errorf("render: template %q not found in cache", page))
		return
	}

	w.WriteHeader(status)

	if err := ts.ExecuteTemplate(w, block, data); err != nil {
		// Status and headers are already written by this point, so a template
		// error here can only be logged, not turned into a different response.
		log.Println("render:", err)
	}
}

/*
serverError renders the shared error page. Only full-page GET handlers
(home/listServices/listContainers) call this. POST action handlers
(stop/start/reload) never do - their failures are shown inline instead,
see serviceAction in handlers.go - a failed "stop" is an expected outcome
the user should see next to the button, not a server crash.
*/
func (app *application) serverError(w http.ResponseWriter, err error) {
	log.Println(err)

	ts, ok := app.templates["error"]
	if !ok {
		// Fallback in case the error template itself is missing/broken
		// otherwise a broken error page would hide the real error.
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusInternalServerError)
	data := ErrorPage{Message: "Something went wrong on the server."}
	if execErr := ts.ExecuteTemplate(w, "base", data); execErr != nil {
		log.Println("serverError:", execErr)
	}
}
