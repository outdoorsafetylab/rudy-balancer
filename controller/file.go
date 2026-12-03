package controller

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"time"

	"service/config"
	"service/dao"
	"service/geoip"
	"service/log"
	"service/model"
	"service/statuspage"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type FileController struct {
	File string
	// Via is the app whose rudymap.tw/app link led here (#19), empty for the
	// plain /v1/<file> route. Many apps download with a library-default
	// User-Agent, so this is the only way to tell them apart.
	Via string
	// Folder, when set, makes this the route for /v1/<Folder>/<path>: File is
	// the folder's probe, the mirror is picked by it, and the redirect goes to
	// <path> in that mirror's folder. Such reads are a web page's assets, not
	// downloads, so they are not recorded (#63).
	Folder string
	// Styles are the paths in Folder served rewritten instead of redirected
	// (see style.go).
	Styles map[string]bool
	// Endpoint is the path the balancer's routes are under (/v1), for the
	// URLs a rewritten style names.
	Endpoint string
	// sources stands in for dao.FileDao.GetSources in tests.
	sources func(ctx context.Context, file string, corsOnly bool) ([]*model.Source, error)
}

// corsAllowHeaders are the request headers a web page's download may send:
// Range and its validators, for resuming.
const corsAllowHeaders = "Range, If-Range, If-None-Match, If-Modified-Since"

// Download redirects to a mirror holding the file. Web pages may call it too
// (#53): every answer carries Access-Control-Allow-Origin: *, a preflight gets
// a 204, and a request carrying Origin is only sent to a mirror the health
// check found serving the file to web pages, since the browser would block the
// download from any other. Apps and plain downloads send no Origin and are
// redirected as before.
func (c *FileController) Download(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
		w.Header().Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.UserAgent() == "okhttp/4.7.2" {
		return
	}
	start := time.Now()
	dao := &dao.FileDao{SiteDao: dao.SiteDao{Context: r.Context()}}
	getSources := c.sources
	if getSources == nil {
		getSources = func(_ context.Context, file string, corsOnly bool) ([]*model.Source, error) {
			return dao.GetSources(file, corsOnly)
		}
	}
	if c.Folder != "" && c.Styles[mux.Vars(r)["path"]] {
		// fetched by the balancer, so any mirror with the folder will do
		sources, err := getSources(r.Context(), c.File, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if len(sources) > 1 {
			// start at a random mirror, then try the others
			i := rand.Intn(len(sources))
			sources = append(sources[i:len(sources):len(sources)], sources[:i]...)
		}
		serveStyle(w, r, sources, c.Endpoint, c.Folder, c.Folder+"/"+mux.Vars(r)["path"])
		return
	}
	corsOnly := r.Header.Get("Origin") != ""
	sources, err := getSources(r.Context(), c.File, corsOnly)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(sources) <= 0 {
		if corsOnly {
			log.Warningf("No sources serving web pages: %s", c.File)
			http.Error(w, fmt.Sprintf("No available sources for web pages: %s", c.File), http.StatusBadGateway)
			return
		}
		log.Warningf("No available sources: %s", c.File)
		http.Error(w, fmt.Sprintf("No available sources: %s", c.File), http.StatusBadGateway)
		return
	}
	src := sources[rand.Intn(len(sources))]
	if corsOnly {
		// a web page: the same mirror for the same client (#58)
		if ip, err := geoip.IPAddress(r); err == nil {
			src = stickySource(sources, ip.String())
		}
	}
	if c.Folder != "" {
		// mux cleans the path first, so <path> cannot climb out of the folder
		http.Redirect(w, r, src.Site.GetRedirectURL(c.Folder+"/"+mux.Vars(r)["path"]), http.StatusFound)
		return
	}
	http.Redirect(w, r, src.URL, http.StatusFound)
	stop := time.Now()
	if !recorded(r) {
		return
	}
	go func() {
		fields := []zapcore.Field{
			zap.String("Method", r.Method),
			zap.String("Referer", r.Referer()),
			zap.String("UserAgent", r.UserAgent()),
			zap.String("SiteName", src.SiteName),
			zap.String("File", src.File),
			zap.Int64("Size", src.Size),
		}
		if c.Via != "" {
			fields = append(fields, zap.String("Via", c.Via))
		}
		id, err := clientID(context.Background(), r, start)
		if err == nil {
			fields = append(fields, zap.String("Client", id))
		} else {
			log.Warningf("Failed to derive client id: %s", err.Error())
		}
		country, err := geoip.Country(r)
		if err == nil {
			fields = append(fields, zap.String("Country", country.Country.IsoCode))
		} else {
			log.Warningf("Failed to determine country: %s", err.Error())
		}
		log.Write(log.Info, fmt.Sprintf("Redirecting: %s => %s", c.File, src.URL), fields...)
		dao.Context = context.Background()
		err = dao.AccumulateRedirect(src)
		if err != nil {
			log.Errorf("Failed to accumuate redirect: %s", err.Error())
		}
		cfg := config.Get()
		metricID := cfg.GetString("statuspage.metrics.redirect_time")
		apiKey := cfg.GetString("statuspage.key")
		pageID := cfg.GetString("statuspage.page")

		// Skip statuspage metrics if not configured
		if metricID == "" || apiKey == "" || pageID == "" {
			log.Debugf("StatusPage metrics not configured, skipping")
			return
		}

		client := &statuspage.Client{Client: http.DefaultClient, APIKey: apiKey}
		err = client.AddDataPoint(pageID, metricID, &statuspage.DataPoint{
			Time:  start,
			Value: float64(stop.Sub(start).Milliseconds()),
		})
		if err != nil {
			log.Errorf("Failed to add metric for redirect time: %s", err.Error())
		}
	}()
}

func (c *FileController) List(w http.ResponseWriter, r *http.Request) {
	dao := &dao.FileDao{SiteDao: dao.SiteDao{Context: r.Context()}}
	files, err := dao.Files()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, r, files)
}

// recorded is whether a redirect counts as a download. A HEAD does not, nor
// does a web page reading part of a file (Origin and Range, as MapLibre reads
// a PMTiles archive through the balancer's style): a map pans with many such
// reads, and each would otherwise count as a download of the whole file.
func recorded(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	return r.Header.Get("Origin") == "" || r.Header.Get("Range") == ""
}
