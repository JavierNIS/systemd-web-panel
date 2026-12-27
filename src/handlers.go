package main

/*
In this file figures all methods used as HandleFunc for the multiplexer
server. To see auxiliary functions, see helper-handlers.go.

Note there's no manual "if r.Method != ..." check in any of these anymore.
Since Go 1.22, net/http.ServeMux matches on method AND path together (see
the "GET " / "POST " prefixes in main.go). If a path matches a registered
pattern but the method doesn't, ServeMux replies 405 automatically - the
check used to be here is now redundant and has been removed.
*/

import (
	"net/http"
)

func (app *application) home(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Server", "Go")
	app.render(w, http.StatusOK, "home", "base", nil)
}

func (app *application) listServices(w http.ResponseWriter, r *http.Request) {
	active, inactive, err := app.systemd.listServices(r.Context())
	if err != nil {
		app.serverError(w, err)
		return
	}

	data := ServicesPage{
		Active:   ServiceTableView{BodyID: "service-table-body-active", Services: active},
		Inactive: ServiceTableView{BodyID: "service-table-body-inactive", Services: inactive},
	}
	app.render(w, http.StatusOK, "services", "base", data)
}

func (app *application) listContainers(w http.ResponseWriter, r *http.Request) {
	if !app.config.DockerEnabled {
		app.render(w, http.StatusOK, "docker", "base", ContainersPage{})
		return
	}

	containers, err := updateListContainers()
	if err != nil {
		app.serverError(w, err)
		return
	}

	data := ContainersPage{Enabled: true, Containers: containers}
	app.render(w, http.StatusOK, "docker", "base", data)
}

func (app *application) stopService(w http.ResponseWriter, r *http.Request) {
	app.serviceAction(w, r, "stop")
}

func (app *application) startService(w http.ResponseWriter, r *http.Request) {
	app.serviceAction(w, r, "start")
}

func (app *application) reloadService(w http.ResponseWriter, r *http.Request) {
	app.serviceAction(w, r, "reload")
}

/*
serviceAction runs a systemctl action on a single unit and always replies
with the small actionResult fragment, success or failure - never the full
error page (see the comment on serverError in app.go for why).

action is always one of "stop"/"start"/"reload" here because it's the
literal string baked into the three wrapper methods above, never something
read from the request - so there's no need to allowlist it. The unit name
still comes from the URL though, so that one *is* validated, inside
runUnitAction.

The request context is passed through so that a client disconnecting
cancels the D-Bus call instead of leaving it to run to completion.
*/
func (app *application) serviceAction(w http.ResponseWriter, r *http.Request, action string) {
	name := r.PathValue("name")
	result := app.systemd.runUnitAction(r.Context(), action, name)

	status := http.StatusOK
	if !result.Success {
		status = http.StatusUnprocessableEntity
	}
	app.render(w, status, "actionResult", "actionResult", result)
}
