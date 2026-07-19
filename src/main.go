package main

import (
	"log"
	"net/http"
)

func main() {
	templates, err := newTemplateCache()
	if err != nil {
		// Fatal is fine right here, unlike inside a request handler: if the
		// templates don't even parse, the server has nothing to serve at all.
		log.Fatal(err)
	}

	app := &application{
		templates: templates,
	}

	muxServer := http.NewServeMux()
	//we are going to add a fileServer so we can manage .css and images in
	//./ui/static/
	fileServer := http.FileServer(http.Dir("./ui/static"))
	muxServer.Handle("GET /static/", http.StripPrefix("/static", fileServer))

	//allow only access to /, the rest is forbidden
	muxServer.HandleFunc("GET /{$}", app.home)
	//We add a handle for listServices function.
	muxServer.HandleFunc("GET /list/services/{$}", app.listServices)
	//We add a handle for listContainers function.
	muxServer.HandleFunc("GET /list/containers/{$}", app.listContainers)

	//Service actions: {name} is a single path segment, read via r.PathValue("name").
	muxServer.HandleFunc("POST /services/{name}/stop/{$}", app.stopService)
	muxServer.HandleFunc("POST /services/{name}/start/{$}", app.startService)
	muxServer.HandleFunc("POST /services/{name}/reload/{$}", app.reloadService)

	log.Print("starting server on port 16767")
	err = http.ListenAndServe(":16767", muxServer)
	if err != nil {
		log.Fatal(err)
	}
}
