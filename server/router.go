package server

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"service/config"
	"service/controller"
	"service/middleware"
	"service/mirror"
	"time"

	_ "net/http/pprof"

	"github.com/gorilla/mux"
)

func newRouter() (*mux.Router, error) {
	cfg := config.Get()

	r := mux.NewRouter()
	r.PathPrefix("/debug/pprof/").Handler(http.DefaultServeMux)
	webroot := &webrootHandler{path: cfg.GetString("webroot")}
	r.PathPrefix("/app").Handler(webroot)
	// The balancer's own documentation pages. Everything else at the root is
	// Rudy Map's site, proxied from the mirrors (the NotFoundHandler below).
	for _, page := range []string{"/deployment", "/developers", "/mirrors", "/faq"} {
		r.Path(page).Handler(webroot)
		r.Path(page + "/").Handler(webroot)
	}
	addReportRoutes(r, webroot)

	prefix := cfg.GetString("endpoint")
	endpoint := r.PathPrefix(prefix).Subrouter()
	endpoint.Use(middleware.Dump)
	endpoint.Use(middleware.NoCache)

	config := &controller.ConfigController{}
	endpoint.HandleFunc("/version", config.GetVersion).Methods("GET")

	qrcode := &controller.QRCodeController{}
	endpoint.HandleFunc("/qrcode", qrcode.Generate).Methods("GET", "HEAD")

	mirror, err := mirror.Get()
	if err != nil {
		return nil, err
	}
	// A folder's routes come first, so its probe file is served as part of
	// the folder (not recorded) rather than by the plain file route below.
	for folder, probe := range mirror.Folders {
		c := folderController(mirror, prefix, folder, probe)
		endpoint.HandleFunc(fmt.Sprintf("/%s/{path:.+}", folder), c.Download).Methods("GET", "HEAD", "OPTIONS")
	}
	for _, files := range mirror.Files {
		for _, file := range files {
			c := &controller.FileController{File: file}
			endpoint.HandleFunc(fmt.Sprintf("/%s", file), c.Download).Methods("GET", "HEAD", "OPTIONS")
		}
	}
	// One explicit route per (app, file) in mirrors.yaml, so an unknown app or
	// file under /via/ is a plain 404 and never lands in the report (#19).
	for _, link := range mirror.ViaLinks() {
		c := &controller.FileController{File: link.File, Via: link.App}
		endpoint.HandleFunc(link.Path(), c.Download).Methods("GET", "HEAD", "OPTIONS")
	}
	// Anything else under /via/ is a 404. Without this it would fall through
	// to the reverse proxy, which redirects unknown paths to a mirror.
	endpoint.Path("/via").HandlerFunc(http.NotFound)
	endpoint.PathPrefix("/via/").HandlerFunc(http.NotFound)
	app := &controller.AppController{}
	endpoint.HandleFunc("/apps", app.List).Methods("GET")
	site := &controller.SiteController{}
	endpoint.HandleFunc("/sites", site.List).Methods("GET")
	file := &controller.FileController{}
	endpoint.HandleFunc("/files", file.List).Methods("GET")
	stats := &controller.StatsController{}
	endpoint.HandleFunc("/stats/daily", stats.DailyStats).Methods("GET")
	endpoint.HandleFunc("/stats/{site}/daily", stats.DailyStats).Methods("GET")
	// Any other path under the endpoint is a 404. It used to fall through to
	// the reverse proxy, which redirected it to <mirror>/v1/<path>: a URL no
	// mirror serves, and without CORS (#63).
	endpoint.PathPrefix("/").HandlerFunc(http.NotFound)
	timeout := 3 * time.Second
	reverseProxy := &proxyHandler{
		Redirects:   make(map[string]string),
		Timeout:     timeout,
		ProbeClient: &http.Client{Timeout: timeout},
		Suffixes: map[string]bool{
			".html": true,
		},
	}
	for _, files := range mirror.Files {
		for _, file := range files {
			reverseProxy.Redirects["/"+file] = filepath.Join(prefix, file)
		}
	}
	for _, site := range mirror.Sites {
		if site.ProxyScheme == "" || site.MonthlyQuota > 0 {
			continue
		}
		url, err := url.Parse(site.GetProxyURL(""))
		if err != nil {
			return nil, err
		}
		reverseProxy.Targets = append(reverseProxy.Targets, &proxyTarget{
			Site:  site,
			Proxy: httputil.NewSingleHostReverseProxy(url),
		})
	}
	r.NotFoundHandler = reverseProxy
	return r, nil
}

// folderController serves /v1/<folder>/<path>: redirected to a mirror by the
// folder's probe, except its styles, which the balancer serves itself.
func folderController(m *mirror.Mirror, endpoint, folder, probe string) *controller.FileController {
	return &controller.FileController{File: folder + "/" + probe, Folder: folder, Styles: m.FolderStyles(folder), Endpoint: endpoint}
}
