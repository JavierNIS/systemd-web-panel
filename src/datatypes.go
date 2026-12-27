package main

// systemdService, which mapped `systemctl list-units --output=json`, is gone:
// unit state now arrives as a typed dbus.UnitStatus, so there is no JSON to
// unmarshal. See listServices in systemd.go.

type Service struct {
	Name   string
	Load   string
	Active string
	Sub    string
	Desc   string
	// Led: "active" | "failed" | "inactive". Normalized state used to paint
	// the same colored dot that Docker containers use.
	Led string
}

type ServicesPage struct {
	Active   ServiceTableView
	Inactive ServiceTableView
}

// ServiceTableView bundles a slice of Service with the tbody id that
// should wrap it. Needed because serviceTable is rendered twice on the
// same page (Active + Inactive) - without a distinct id per call, both
// tables would render <tbody id="service-table-body">, i.e. duplicate ids
// on the same page, and the filter inputs (which target one id each)
// would only ever find the first match.
type ServiceTableView struct {
	BodyID   string
	Services []Service
}

// ErrorPage is the data for the shared error page (see ui/html/error.tmpl.html).
type ErrorPage struct {
	Message string
}

// LoginPage is the data for the login form. Error is shown above the form
// after a rejected attempt; it is deliberately vague ("invalid credentials"
// rather than "no such user" / "wrong password") so a failed login leaks
// nothing about what was wrong.
type LoginPage struct {
	Error string
}

// ActionResult is the data for the small inline fragment returned by the
// service action endpoints (stop/start/reload). It is rendered standalone,
// not wrapped in "base", since it's injected into an existing page by JS
// rather than being a full page load.
type ActionResult struct {
	Success bool
	Message string
}

// dockerContainer maps the output of `docker ps --format '{{json .}}'`
// (one independent JSON line per container, not an array).
type dockerContainer struct {
	Names  string `json:"Names"`
	Image  string `json:"Image"`
	Status string `json:"Status"`
	Ports  string `json:"Ports"`
	State  string `json:"State"`
}

type Container struct {
	Name   string
	Image  string
	Status string
	Ports  string
	// Led: same vocabulary as Service.Led ("active" | "failed" | "inactive")
	Led string
}

// ContainersPage is the data for the containers page. Enabled mirrors the
// docker_enabled setting: when it is false the page explains how to turn
// Docker on instead of showing a table.
type ContainersPage struct {
	Enabled    bool
	Containers []Container
}
