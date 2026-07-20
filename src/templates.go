package main

import "html/template"

/*
newTemplateCache parses every template set once, at startup, instead of on
every request. Handlers just look up an already-parsed *template.Template
by name and call ExecuteTemplate on it, no disk I/O or parsing per request.

Each map entry lists exactly the files that page needs: base + the page
itself + whichever partials that page's templates reference. "actionResult"
has no base, because it's rendered standalone as a small HTML fragment, not
as a full page.

TODO: In the future a map[string][]string will be added as an argument of the function
for further customization.
*/
func newTemplateCache() (map[string]*template.Template, error) {
	cache := map[string]*template.Template{}

	pages := map[string][]string{
		"home": {
			"./ui/html/base.tmpl.html",
			"./ui/html/home.tmpl.html",
			"./ui/html/partials/nav.tmpl.html",
		},
		"services": {
			"./ui/html/base.tmpl.html",
			"./ui/html/services.tmpl.html",
			"./ui/html/partials/led.tmpl.html",
			"./ui/html/partials/serviceTable.tmpl.html",
			"./ui/html/partials/nav.tmpl.html",
		},
		"docker": {
			"./ui/html/base.tmpl.html",
			"./ui/html/docker.tmpl.html",
			"./ui/html/partials/led.tmpl.html",
			"./ui/html/partials/containerTable.tmpl.html",
			"./ui/html/partials/nav.tmpl.html",
		},
		"error": {
			"./ui/html/base.tmpl.html",
			"./ui/html/error.tmpl.html",
		},
		"login": {
			"./ui/html/base.tmpl.html",
			"./ui/html/login.tmpl.html",
		},
		"actionResult": {
			"./ui/html/partials/actionResult.tmpl.html",
		},
	}

	for name, files := range pages {
		ts, err := template.ParseFiles(files...)
		if err != nil {
			return nil, err
		}
		cache[name] = ts
	}

	return cache, nil
}
