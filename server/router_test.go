package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"service/config"
	"service/log"
	"service/mirror"

	"github.com/gorilla/mux"
)

// Builds the real router from config/mirrors.yaml and checks the /via/ paths
// (#19). Known links are checked by route template only, so no handler
// touches Firestore; unknown ones are served, since http.NotFound doesn't.
func TestViaRoutes(t *testing.T) {
	// docker.yaml points at /mirrors.yaml inside the image.
	os.Setenv("MIRRORS_FILE", "../config/mirrors.yaml")
	defer os.Unsetenv("MIRRORS_FILE")
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	// middleware.Dump logs every request it sees.
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	r, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	m, err := mirror.Get()
	if err != nil {
		t.Fatal(err)
	}

	// Every link the portal generates has its own route. Checking all of them,
	// not a sample, catches a single file left unregistered.
	links := m.ViaLinks()
	if len(links) < 20 {
		t.Fatalf("only %d via links from mirrors.yaml; expected the oruxmaps/gts/wadi/carto set", len(links))
	}
	for _, link := range links {
		want := "/v1" + link.Path()
		var match mux.RouteMatch
		if !r.Match(httptest.NewRequest("GET", want, nil), &match) || match.MatchErr != nil || match.Route == nil {
			t.Errorf("%s: no route", want)
			continue
		}
		if got, _ := match.Route.GetPathTemplate(); got != want {
			t.Errorf("%s: matched %s, want its own route", want, got)
		}
	}

	// The three files alpha-rudy/taiwan-topo's Taiwan *-cedric.xml download
	// must be routed before those XML files switch to via paths.
	for _, file := range []string{"MOI_OSM_Taiwan_TOPO_Rudy_locus.zip", "MOI_OSM_Taiwan_TOPO_Rudy_locus_style.zip", "hgtmix.zip"} {
		want := "/v1/via/locus/" + file
		var match mux.RouteMatch
		r.Match(httptest.NewRequest("GET", want, nil), &match)
		if match.Route == nil {
			t.Errorf("%s: no route", want)
			continue
		}
		if got, _ := match.Route.GetPathTemplate(); got != want {
			t.Errorf("%s: matched %q, want its own route", want, got)
		}
	}

	// The plain route is untouched.
	var plain mux.RouteMatch
	r.Match(httptest.NewRequest("GET", "/v1/MOI_OSM_Taiwan_TOPO_Rudy.zip", nil), &plain)
	if plain.Route == nil {
		t.Error("/v1/MOI_OSM_Taiwan_TOPO_Rudy.zip: no route")
	} else if got, _ := plain.Route.GetPathTemplate(); got != "/v1/MOI_OSM_Taiwan_TOPO_Rudy.zip" {
		t.Errorf("/v1/MOI_OSM_Taiwan_TOPO_Rudy.zip matched %s", got)
	}

	// Pairs the portal never generates get a 404, not the reverse proxy's
	// redirect to a mirror.
	for _, path := range []string{
		"/v1/via/oruxmaps/MOI_OSM_Taiwan_TOPO_Rudy.zip",  // OruxMaps has no bundle link
		"/v1/via/bogus/MOI_OSM_Taiwan_TOPO_Rudy.map.zip", // unknown app
		"/v1/via/oruxmaps/nope.zip",                      // unknown file
		"/v1/via/",
		"/v1/via",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d (Location %q), want 404", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// A web page's preflight to a file route reaches Download, which answers it
// without Firestore (#53), instead of the router's 405.
func TestFileRoutesAnswerPreflight(t *testing.T) {
	os.Setenv("MIRRORS_FILE", "../config/mirrors.yaml")
	defer os.Unsetenv("MIRRORS_FILE")
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	r, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	m, err := mirror.Get()
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"/v1/MOI_OSM_Taiwan_TOPO_Rudy.map.zip", "/v1/rudymap_regions.json", "/v1/AW3D30_OSM_Alps-Core_TOPO_Rudy.pmtiles", "/v1" + m.ViaLinks()[0].Path()}
	for _, path := range paths {
		req := httptest.NewRequest("OPTIONS", path, nil)
		req.Header.Set("Origin", "https://cairn.tw")
		req.Header.Set("Access-Control-Request-Method", "GET")
		req.Header.Set("Access-Control-Request-Headers", "range")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("OPTIONS %s: %d, Access-Control-Allow-Origin %q; want 204 with *", path, rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

// Paths under /v1/ with no route are a 404, not the reverse proxy's redirect
// to <mirror>/v1/<path> (#63); listed files keep their own routes.
func TestUnknownEndpointPathsAre404(t *testing.T) {
	os.Setenv("MIRRORS_FILE", "../config/mirrors.yaml")
	defer os.Unsetenv("MIRRORS_FILE")
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	r, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/no-such-file.zip", "/v1/no-such-folder/style.json"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("HEAD", path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d (Location %q), want 404", path, w.Code, w.Header().Get("Location"))
		}
	}
	var match mux.RouteMatch
	r.Match(httptest.NewRequest("GET", "/v1/hgtmix.zip", nil), &match)
	if got, _ := match.Route.GetPathTemplate(); got != "/v1/hgtmix.zip" {
		t.Errorf("/v1/hgtmix.zip matched %q", got)
	}
	// The PMTiles style folder in mirrors.yaml has its route, and files.json
	// stands for it: mirror_doctor expands a folder by that name.
	m, err := mirror.Get()
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Folders["rudymap_pmtiles_style"]; got != "files.json" {
		t.Errorf("rudymap_pmtiles_style stands for %q, want files.json", got)
	}
	// its two styles are served rewritten, the rest of it redirected
	c := folderController(m, "/v1", "rudymap_pmtiles_style", "files.json")
	if got := c.Styles; len(got) != 2 || !got["style.json"] || !got["paper.json"] {
		t.Errorf("rudymap_pmtiles_style styles %v, want style.json and paper.json", got)
	}
	if c.File != "rudymap_pmtiles_style/files.json" || c.Folder != "rudymap_pmtiles_style" || c.Endpoint != "/v1" {
		t.Errorf("folder controller %q %q %q", c.File, c.Folder, c.Endpoint)
	}
	match = mux.RouteMatch{}
	r.Match(httptest.NewRequest("GET", "/v1/rudymap_pmtiles_style/glyphs/Noto%20Sans%20Regular/0-255.pbf", nil), &match)
	if match.Route == nil {
		t.Fatal("/v1/rudymap_pmtiles_style/... matched no route")
	}
	if got, _ := match.Route.GetPathTemplate(); got != "/v1/rudymap_pmtiles_style/{path:.+}" {
		t.Errorf("/v1/rudymap_pmtiles_style/... matched %q", got)
	}
}

// A folder in mirrors.yaml gets its route from newRouter, ahead of the file
// routes, with the rest of the path in the variable the handler reads (#63).
func TestFolderRoute(t *testing.T) {
	dir := t.TempDir()
	file := dir + "/mirrors.yaml"
	yaml := "files:\n  weekly:\n  - a.map.zip\nfolders:\n  style: version.txt\nsites:\n- name: up\n  host: up.example.org\n  weight: 1\n"
	if err := os.WriteFile(file, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Setenv("MIRRORS_FILE", file)
	defer os.Unsetenv("MIRRORS_FILE")
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	r, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	for path, rest := range map[string]string{
		"/v1/style/style.json":         "style.json",
		"/v1/style/version.txt":        "version.txt",
		"/v1/style/glyphs/a/0-255.pbf": "glyphs/a/0-255.pbf",
	} {
		var match mux.RouteMatch
		if !r.Match(httptest.NewRequest("HEAD", path, nil), &match) || match.Route == nil {
			t.Errorf("%s: no route", path)
			continue
		}
		if got, _ := match.Route.GetPathTemplate(); got != "/v1/style/{path:.+}" {
			t.Errorf("%s: matched %q, want the folder route", path, got)
		}
		if match.Vars["path"] != rest {
			t.Errorf("%s: path %q, want %q", path, match.Vars["path"], rest)
		}
	}
}

// /deployment, /developers, /mirrors and /faq are the balancer's own pages, served from the
// webroot; the rest of the root still goes to Rudy Map's site on the mirrors.
func TestDocumentationPages(t *testing.T) {
	os.Setenv("MIRRORS_FILE", "../config/mirrors.yaml")
	defer os.Unsetenv("MIRRORS_FILE")
	os.Setenv("WEBROOT", "../webroot")
	defer os.Unsetenv("WEBROOT")
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	r, err := newRouter()
	if err != nil {
		t.Fatal(err)
	}
	for path, title := range map[string]string{
		"/deployment":  "<title>部署架構 - 魯地圖分流器</title>",
		"/deployment/": "<title>部署架構 - 魯地圖分流器</title>",
		"/developers":  "<title>開發者整合 - 魯地圖分流器</title>",
		"/developers/": "<title>開發者整合 - 魯地圖分流器</title>",
		"/mirrors":     "<title>架設鏡像站 - 魯地圖分流器</title>",
		"/mirrors/":    "<title>架設鏡像站 - 魯地圖分流器</title>",
		"/faq":         "<title>常見問題 - 魯地圖分流器</title>",
		"/faq/":        "<title>常見問題 - 魯地圖分流器</title>",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), title) {
			t.Errorf("%s: status %d, want 200 with %s", path, w.Code, title)
		}
	}
	// A path below a page is not the page: it goes to the root handler.
	var match mux.RouteMatch
	if r.Match(httptest.NewRequest("GET", "/developers/x", nil), &match) && match.Route != nil {
		t.Errorf("/developers/x matched %v, want no route", match.Route)
	}
}
