package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"service/config"
	"service/log"
	"strings"
	"testing"

	"github.com/gorilla/mux"
)

func reportRouter(t *testing.T) *mux.Router {
	t.Helper()
	os.Setenv("MIRRORS_FILE", "../config/mirrors.yaml")
	t.Cleanup(func() { os.Unsetenv("MIRRORS_FILE") })
	os.Setenv("WEBROOT", "../webroot")
	t.Cleanup(func() { os.Unsetenv("WEBROOT") })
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
	return r
}

func get(r http.Handler, host, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	if host != "" {
		req.Host = host
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// The list, each period's page and its data are the balancer's own; they
// must not fall through to Rudy Map's site on the mirrors.
func TestReportRoutes(t *testing.T) {
	r := reportRouter(t)
	for path, want := range map[string]string{
		"/reports":              "<title>季度報告 - 魯地圖分流器</title>",
		"/reports/":             "<title>季度報告 - 魯地圖分流器</title>",
		"/reports/index.json":   `"period": "2026-Q3"`,
		"/reports/2026-Q3.json": `"downstreams_rev"`,
		"/reports/2026-Q3":      `<meta property="og:title" content="魯地圖季度報告 2026-Q3">`,
	} {
		w := get(r, "", path)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: status %d, want 200 with %s", path, w.Code, want)
		}
	}
	if w := get(r, "", "/reports/2026-Q3.png"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" {
		t.Errorf("/reports/2026-Q3.png: status %d, Content-Type %q", w.Code, w.Header().Get("Content-Type"))
	}
	// Anything else below /reports is not ours: no route, so it goes to the
	// root handler like any other path of Rudy Map's site.
	for _, path := range []string{"/reports/2026-Q5", "/reports/report.html", "/reports/x.json"} {
		var match mux.RouteMatch
		if r.Match(httptest.NewRequest("GET", path, nil), &match) && match.Route != nil {
			t.Errorf("%s matched a route, want none", path)
		}
	}
}

// A period's page carries its Open Graph tags, always naming rudymap.tw:
// the request's Host never reaches the page.
func TestReportPageOpenGraph(t *testing.T) {
	r := reportRouter(t)
	w := get(r, `evil.example"><script>`, "/reports/2026-Q3")
	body := w.Body.String()
	for _, tag := range []string{
		`<meta property="og:url" content="https://rudymap.tw/reports/2026-Q3">`,
		`<meta property="og:image" content="https://rudymap.tw/reports/2026-Q3.png">`,
		`<meta property="og:image:width" content="1200">`,
		`集中在週五到週日`,
	} {
		if !strings.Contains(body, tag) {
			t.Errorf("missing %s", tag)
		}
	}
	head0 := body[:strings.Index(body, "</head>")]
	if !strings.Contains(head0, `<meta property="og:description" content="2026-07-01 至 2026-09-30，每週平均下載 1486 次，49.1% 集中在週五到週日。`) {
		t.Error("og:description missing from the head")
	}
	if strings.Contains(body, "evil.example") {
		t.Error("the request's Host reached the page")
	}
	head := body[:strings.Index(body, "</head>")]
	if !strings.Contains(head, `property="og:title"`) {
		t.Error("og tags are not in the head")
	}
	if w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("Cache-Control %q, want no-cache", w.Header().Get("Cache-Control"))
	}
}

// A well-formed period with no data file is the page, saying it has no
// report, with a 404 and no Open Graph tags.
func TestReportPageWithoutData(t *testing.T) {
	r := reportRouter(t)
	w := get(r, "", "/reports/2099-Q1")
	if w.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "找不到這一期的報告") || strings.Contains(body, "og:title") {
		t.Error("want the page without Open Graph tags")
	}
}

// The tags go in front of the page's one closing head tag; a second one (in a
// comment, say) would take them instead.
func TestReportPageHasOneHeadEnd(t *testing.T) {
	b, err := os.ReadFile("../webroot/reports/report.html")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "</head>"); n != 1 {
		t.Errorf("report.html has %d closing head tags, want 1", n)
	}
}

// A quote or angle bracket in the data must not break out of the attribute.
func TestMetaTagEscapes(t *testing.T) {
	got := metaTag("og:title", `a"><script>alert(1)</script>`)
	want := `<meta property="og:title" content="a&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;">`
	if got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// The old site's 301 keeps a trailing slash after the period; it lands on the
// page, query kept.
func TestReportPageTrailingSlash(t *testing.T) {
	r := reportRouter(t)
	w := get(r, "", "/reports/2026-Q3/?card=1")
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/reports/2026-Q3?card=1" {
		t.Errorf("status %d, Location %q; want 301 to /reports/2026-Q3?card=1", w.Code, w.Header().Get("Location"))
	}
}

// A period's data file that does not exist is a 404, not the portal page.
func TestReportFilesMissing(t *testing.T) {
	r := reportRouter(t)
	for _, path := range []string{"/reports/2099-Q1.json", "/reports/2099-Q1.png"} {
		w := get(r, "", path)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, w.Code)
		}
	}
}
