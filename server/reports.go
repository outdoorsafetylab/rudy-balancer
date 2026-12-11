package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"

	"github.com/gorilla/mux"
)

// The quarterly reports: /reports lists them, /reports/<period> shows one.
// Their data (<period>.json, the link-preview card <period>.png, index.json)
// sits beside the pages in webroot/reports, written by tools/report.
const (
	reportPeriod = `[0-9]{4}-(?:Q[1-4]|H[12]|Y)`
	// og:url and og:image always name the main entry, whichever host the
	// request came in on: a preview shared from rudy.oslab.tw still links to
	// rudymap.tw, and nothing from the request reaches the page.
	reportOrigin = "https://rudymap.tw"
)

func addReportRoutes(r *mux.Router, webroot *webrootHandler) {
	r.Path("/reports").Handler(webroot)
	r.Path("/reports/").Handler(webroot)
	r.Path("/reports/{file:index\\.json|" + reportPeriod + "\\.(?:json|png)}").Handler(&reportFileHandler{webroot: webroot})
	r.Path("/reports/{period:" + reportPeriod + "}").Handler(&reportHandler{path: webroot.path})
	// The old site's links keep whatever followed the period, a trailing
	// slash included; the page lives at the URL without it.
	r.Path("/reports/{period:" + reportPeriod + "}/").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := "/reports/" + mux.Vars(r)["period"]
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	})
}

// reportFileHandler serves a report's data file, or a 404 when it is missing:
// the webroot handler would answer a missing file with the portal page, a
// 200 that a JSON reader or a link preview would take for the file.
type reportFileHandler struct {
	webroot *webrootHandler
}

func (h *reportFileHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	st, err := os.Stat(filepath.Join(h.webroot.path, "reports", mux.Vars(r)["file"]))
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	h.webroot.ServeHTTP(w, r)
}

// reportHandler serves one period's page with that period's Open Graph tags.
// The page draws its numbers and charts in the browser, so without these a
// link preview (Facebook, LINE) would show nothing of the report.
type reportHandler struct {
	path string
}

func (h *reportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	period := mux.Vars(r)["period"]
	page, err := os.ReadFile(filepath.Join(h.path, "reports", "report.html"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	tags, ok := reportTags(h.path, period)
	if !ok {
		// The page says so itself; the status tells crawlers too.
		w.WriteHeader(http.StatusNotFound)
		w.Write(page)
		return
	}
	w.Write(bytes.Replace(page, []byte("</head>"), []byte(tags+"</head>"), 1))
}

// reportTags returns the period's Open Graph tags, or false when the period
// has no data file.
func reportTags(webroot, period string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(webroot, "reports", period+".json"))
	if err != nil {
		return "", false
	}
	var report struct {
		Start  string `json:"start"`
		End    string `json:"end"`
		Totals struct {
			PerWeek   int64 `json:"per_week"`
			Downloads int64 `json:"downloads"`
			FriToSun  int64 `json:"fri_to_sun"`
		} `json:"totals"`
	}
	if json.Unmarshal(data, &report) != nil {
		return "", false
	}
	// One decimal, like the page and the card, so a preview never shows two
	// different numbers side by side.
	var weekend float64
	if report.Totals.Downloads > 0 {
		weekend = float64(report.Totals.FriToSun) * 100 / float64(report.Totals.Downloads)
	}
	tags := metaTag("og:type", "article") +
		metaTag("og:title", "魯地圖季度報告 "+period) +
		metaTag("og:description", fmt.Sprintf("%s 至 %s，每週平均下載 %d 次，%.1f%% 集中在週五到週日。感謝鏡像站志工與圖資作者。",
			report.Start, report.End, report.Totals.PerWeek, weekend)) +
		metaTag("og:url", reportOrigin+"/reports/"+period)
	if _, err := os.Stat(filepath.Join(webroot, "reports", period+".png")); err == nil {
		tags += metaTag("og:image", reportOrigin+"/reports/"+period+".png") +
			metaTag("og:image:width", "1200") +
			metaTag("og:image:height", "630")
	}
	return tags, true
}

func metaTag(property, content string) string {
	return fmt.Sprintf(`<meta property="%s" content="%s">`, property, html.EscapeString(content))
}
