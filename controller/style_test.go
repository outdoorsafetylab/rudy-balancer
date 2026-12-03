package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"service/config"
	"service/log"
	"service/model"

	"github.com/gorilla/mux"
)

// The shape of the published style: relative glyphs, sprite and archives.
const relativeStyle = `{"version":8,"name":"A & B <test>","glyphs":"glyphs/{fontstack}/{range}.pbf","sprite":"sprite/sprite",` +
	`"sources":{"topo":{"type":"vector","url":"pmtiles://MOI_OSM_Taiwan_TOPO_Rudy.pmtiles"},` +
	`"dem":{"type":"raster-dem","url":"pmtiles://taiwan_dem.pmtiles","tileSize":512},` +
	`"web":{"type":"raster","url":"https://tiles.example.org/tilejson"}},` +
	`"layers":[{"id":"z","type":"background","paint":{"background-color":"#fff"}},{"id":"a","type":"line","source":"topo","source-layer":"x"}]}`

func decodeStyle(t *testing.T, b []byte) map[string]interface{} {
	t.Helper()
	var v map[string]interface{}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("not JSON: %v: %s", err, b)
	}
	return v
}

func sourceURL(style map[string]interface{}, id string) string {
	return style["sources"].(map[string]interface{})[id].(map[string]interface{})["url"].(string)
}

func TestRewriteStyle(t *testing.T) {
	out, err := rewriteStyle([]byte(relativeStyle), "style", "https://e.example")
	if err != nil {
		t.Fatal(err)
	}
	s := decodeStyle(t, out)
	for got, want := range map[string]string{
		s["glyphs"].(string): "https://e.example/v1/style/glyphs/{fontstack}/{range}.pbf",
		s["sprite"].(string): "https://e.example/v1/style/sprite/sprite",
		sourceURL(s, "topo"): "pmtiles://https://e.example/v1/MOI_OSM_Taiwan_TOPO_Rudy.pmtiles",
		sourceURL(s, "dem"):  "pmtiles://https://e.example/v1/taiwan_dem.pmtiles",
		sourceURL(s, "web"):  "https://tiles.example.org/tilejson", // absolute: kept
		s["name"].(string):   "A & B <test>",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if !bytes.Contains(out, []byte(`"name":"A & B <test>"`)) {
		t.Errorf("text escaped: %s", out)
	}
	// layers byte for byte, in order
	var in, got map[string]json.RawMessage
	_ = json.Unmarshal([]byte(relativeStyle), &in)
	_ = json.Unmarshal(out, &got)
	if !bytes.Equal(in["layers"], got["layers"]) {
		t.Errorf("layers changed:\n%s\n%s", in["layers"], got["layers"])
	}
	// a style already absolute is left as it is
	again, err := rewriteStyle(out, "style", "https://other.example")
	if err != nil {
		t.Fatal(err)
	}
	if a := decodeStyle(t, again); a["glyphs"] != s["glyphs"] || sourceURL(a, "topo") != sourceURL(s, "topo") {
		t.Errorf("absolute URLs rewritten: %s", again)
	}
	// a sprite list
	list := strings.Replace(relativeStyle, `"sprite":"sprite/sprite"`, `"sprite":[{"id":"default","url":"sprite/sprite"},{"id":"x","url":"https://x.example/s"}]`, 1)
	out, err = rewriteStyle([]byte(list), "style", "https://e.example")
	if err != nil {
		t.Fatal(err)
	}
	sprites := decodeStyle(t, out)["sprite"].([]interface{})
	if u := sprites[0].(map[string]interface{})["url"]; u != "https://e.example/v1/style/sprite/sprite" {
		t.Errorf("sprite list: %v", u)
	}
	if u := sprites[1].(map[string]interface{})["url"]; u != "https://x.example/s" {
		t.Errorf("absolute sprite in list: %v", u)
	}
	for _, bad := range []string{`<html>`, `{"version":8}`, `{"sources":{},"sprite":7}`} {
		if _, err := rewriteStyle([]byte(bad), "style", "https://e.example"); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestServeStyle(t *testing.T) {
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	var hits int32
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rudy/style/style.json" {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&hits, 1)
		_, _ = io.WriteString(w, relativeStyle)
	}))
	defer mirror.Close()
	host := strings.TrimPrefix(mirror.URL, "http://")
	good := &model.Site{Name: "good", Host: host, Prefix: "/rudy", RedirectScheme: "http", Weight: 1}
	gone := &model.Site{Name: "gone", Host: host, Prefix: "/gone", RedirectScheme: "http", Weight: 1}
	modified := time.Unix(1796000000, 0)
	var sites []*model.Site
	var corsAsked []bool
	c := &FileController{File: "style/files.json", Folder: "style", Styles: map[string]bool{"style.json": true},
		sources: func(_ context.Context, file string, corsOnly bool) ([]*model.Source, error) {
			corsAsked = append(corsAsked, corsOnly)
			var out []*model.Source
			for _, s := range sites {
				out = append(out, &model.Source{Site: s, SiteName: s.Name, File: file, URL: s.GetRedirectURL(file), LastModified: modified})
			}
			return out, nil
		}}
	r := mux.NewRouter()
	r.HandleFunc("/v1/style/{path:.+}", c.Download)
	serve := func(method, path, host string, h map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Host = host
		req.Header.Set("Origin", "https://page.example")
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	styleCache.Lock()
	styleCache.m = map[string]*cachedStyle{}
	styleCache.Unlock()

	// a mirror without the style is skipped for the next one
	sites = []*model.Site{gone, good}
	rec := serve("GET", "/v1/style/style.json", "rudy.oslab.tw", map[string]string{"X-Forwarded-Proto": "https"})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET style: %d %s", rec.Code, rec.Body)
	}
	s := decodeStyle(t, rec.Body.Bytes())
	if s["glyphs"] != "https://rudy.oslab.tw/v1/style/glyphs/{fontstack}/{range}.pbf" ||
		sourceURL(s, "topo") != "pmtiles://https://rudy.oslab.tw/v1/MOI_OSM_Taiwan_TOPO_Rudy.pmtiles" {
		t.Errorf("not pointed at the entry it came in by: %s", rec.Body)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", rec.Header())
	}
	if len(corsAsked) != 1 || corsAsked[0] {
		t.Errorf("sources asked with corsOnly %v, want false: the balancer fetches it", corsAsked)
	}

	// the other entry gets its own URLs from the cached copy
	rec = serve("GET", "/v1/style/style.json", "rudymap.tw", map[string]string{"X-Forwarded-Proto": "https", "Accept-Encoding": "gzip"})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip: %d %v", rec.Code, rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if s := decodeStyle(t, plain); s["sprite"] != "https://rudymap.tw/v1/style/sprite/sprite" {
		t.Errorf("gzip body: %s", plain)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("mirror asked %d times, want once (cached)", n)
	}

	// a new copy on the mirror is fetched again
	modified = modified.Add(time.Hour)
	if rec = serve("HEAD", "/v1/style/style.json", "rudymap.tw", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") == "" {
		t.Errorf("HEAD: %d, %d bytes, length %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Errorf("mirror asked %d times after its copy changed, want 2", n)
	}

	// everything else in the folder is still redirected
	if rec = serve("GET", "/v1/style/sprite/sprite.json", "rudymap.tw", nil); rec.Code != http.StatusFound {
		t.Errorf("sprite: %d, want 302", rec.Code)
	}
	if rec = serve("OPTIONS", "/v1/style/style.json", "rudymap.tw", nil); rec.Code != http.StatusNoContent {
		t.Errorf("OPTIONS: %d, want 204", rec.Code)
	}
	if rec = serve("GET", "/v1/style/style.json", `evil.example/"x`, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad host: %d, want 400", rec.Code)
	}

	// no mirror serves it, or none has the folder
	styleCache.Lock()
	styleCache.m = map[string]*cachedStyle{}
	styleCache.Unlock()
	sites = []*model.Site{gone}
	if rec = serve("GET", "/v1/style/style.json", "rudymap.tw", nil); rec.Code != http.StatusBadGateway {
		t.Errorf("no mirror serves it: %d, want 502", rec.Code)
	}
	sites = nil
	if rec = serve("GET", "/v1/style/style.json", "rudymap.tw", nil); rec.Code != http.StatusBadGateway {
		t.Errorf("no mirror has the folder: %d, want 502", rec.Code)
	}
}
