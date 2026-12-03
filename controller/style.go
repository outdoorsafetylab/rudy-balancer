package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"service/log"
	"service/model"
)

// A folder's styles (the PMTiles style.json and paper.json) are served by the
// balancer itself instead of redirected. Their glyphs, sprite and pmtiles://
// sources are relative paths, which a web page cannot use: MapLibre GL JS
// refuses a relative sprite and reads the rest against the page, and the
// archives sit beside the folder, not in it. So the balancer fetches the style
// from a mirror and points those paths at itself, under the entry the page came
// in by (rudymap.tw, or the backup rudy.oslab.tw): a page that loads the style
// from either entry reads everything through that entry, and every file the
// style names is still redirected to a mirror.

// styleBase stands for "<scheme>://<entry host><endpoint>" (endpoint being
// /v1) in a cached style until a request fills it in.
const styleBase = "__RUDY_BALANCER_BASE__"

const (
	styleMaxBytes = 16 << 20         // a style is about 0.6 MB
	styleTTL      = 10 * time.Minute // a cached style is fetched again after this
	styleTimeout  = 10 * time.Second // to fetch a style from a mirror
)

var absoluteURL = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

// rewriteStyle points a style's relative glyphs and sprite at base/<folder>/
// and its relative pmtiles:// sources at base/, base being the balancer's
// endpoint (https://rudymap.tw/v1). Anything else is kept as it is; layers are
// copied byte for byte.
func rewriteStyle(body []byte, folder, base string) ([]byte, error) {
	var style map[string]json.RawMessage
	if err := json.Unmarshal(body, &style); err != nil {
		return nil, err
	}
	if _, ok := style["sources"]; !ok {
		return nil, errors.New("not a style: no sources")
	}
	inFolder := func(p string) string {
		if absoluteURL.MatchString(p) {
			return p
		}
		return base + "/" + folder + "/" + strings.TrimPrefix(p, "/")
	}
	set := func(key string, v interface{}) error {
		b, err := marshal(v)
		style[key] = b
		return err
	}
	if raw, ok := style["glyphs"]; ok {
		var glyphs string
		if err := json.Unmarshal(raw, &glyphs); err != nil {
			return nil, fmt.Errorf("glyphs: %w", err)
		}
		if err := set("glyphs", inFolder(glyphs)); err != nil {
			return nil, err
		}
	}
	if raw, ok := style["sprite"]; ok {
		var one string
		var many []map[string]json.RawMessage
		if json.Unmarshal(raw, &one) == nil {
			if err := set("sprite", inFolder(one)); err != nil {
				return nil, err
			}
		} else if json.Unmarshal(raw, &many) == nil {
			for _, s := range many {
				var u string
				if err := json.Unmarshal(s["url"], &u); err != nil {
					return nil, fmt.Errorf("sprite url: %w", err)
				}
				b, err := marshal(inFolder(u))
				if err != nil {
					return nil, err
				}
				s["url"] = b
			}
			if err := set("sprite", many); err != nil {
				return nil, err
			}
		} else {
			return nil, errors.New("sprite: neither a URL nor a list")
		}
	}
	var sources map[string]map[string]json.RawMessage
	if err := json.Unmarshal(style["sources"], &sources); err != nil {
		return nil, fmt.Errorf("sources: %w", err)
	}
	for _, s := range sources {
		var u string
		if json.Unmarshal(s["url"], &u) != nil || !strings.HasPrefix(u, "pmtiles://") {
			continue
		}
		name := strings.TrimPrefix(u, "pmtiles://")
		if absoluteURL.MatchString(name) {
			continue
		}
		b, err := marshal("pmtiles://" + base + "/" + strings.TrimPrefix(name, "/"))
		if err != nil {
			return nil, err
		}
		s["url"] = b
	}
	if err := set("sources", sources); err != nil {
		return nil, err
	}
	return marshal(style)
}

// marshal is json.Marshal without escaping <, > and &, which style text may hold.
func marshal(v interface{}) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// A style is cached by its path for styleTTL, whichever mirror it came from:
// the mirrors offered are the ones holding the newest folder, so they serve
// the same style, and a new release reaches pages within styleTTL.
type cachedStyle struct {
	body    []byte // rewritten, with styleBase for the entry
	fetched time.Time
}

var styleCache = struct {
	sync.Mutex
	m map[string]*cachedStyle // by style path
}{m: map[string]*cachedStyle{}}

var styleClient = &http.Client{Timeout: styleTimeout}

// entryHost is a request's Host as it may go into a URL: a name or address
// and an optional port, nothing that could break out of the JSON string.
var entryHost = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$|^\[[0-9A-Fa-f:.]+\](:[0-9]+)?$`)

// requestBase is "<scheme>://<host>" of the entry a request came in by.
func requestBase(r *http.Request) (string, error) {
	if !entryHost.MatchString(r.Host) {
		return "", fmt.Errorf("bad host: %q", r.Host)
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	// Cloud Run ends TLS in front of the service and says so in this header
	if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
		scheme = p
	}
	return scheme + "://" + r.Host, nil
}

// fetchStyle returns the rewritten style at path: from the cache, or from
// the first of sources that serves it. sources may hold a mirror more than
// once (once per unit of weight); each is tried once.
func fetchStyle(ctx context.Context, sources []*model.Source, folder, path string) ([]byte, error) {
	// with no mirror left to read what the style names, a cached copy is no use
	if len(sources) == 0 {
		return nil, fmt.Errorf("no mirror has %s", path)
	}
	styleCache.Lock()
	c := styleCache.m[path]
	styleCache.Unlock()
	if c != nil && time.Since(c.fetched) < styleTTL {
		return c.body, nil
	}
	var errs []string
	tried := map[string]bool{}
	for _, src := range sources {
		url := src.Site.GetRedirectURL(path)
		if tried[url] {
			continue
		}
		tried[url] = true
		body, err := getStyle(ctx, url)
		if err == nil {
			body, err = rewriteStyle(body, folder, styleBase)
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %s", src.SiteName, err))
			continue
		}
		styleCache.Lock()
		styleCache.m[path] = &cachedStyle{body: body, fetched: time.Now()}
		styleCache.Unlock()
		return body, nil
	}
	return nil, fmt.Errorf("no mirror served %s: %s", path, strings.Join(errs, "; "))
}

func getStyle(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := styleClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, styleMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > styleMaxBytes {
		return nil, errors.New("too large")
	}
	return body, nil
}

// serveStyle answers a request for a folder's style with the style rewritten
// for the entry it came in by, under endpoint (/v1). sources are the folder's
// mirrors, in the order to try them.
func serveStyle(w http.ResponseWriter, r *http.Request, sources []*model.Source, endpoint, folder, path string) {
	base, err := requestBase(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	body, err := fetchStyle(r.Context(), sources, folder, path)
	if err != nil {
		log.Warningf("%s", err.Error())
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	body = bytes.ReplaceAll(body, []byte(styleBase), []byte(base+endpoint))
	h := w.Header()
	h.Set("Content-Type", "application/json")
	// it changes with each weekly release; a page soon sees the new one
	h.Set("Cache-Control", "public, max-age=300")
	h.Add("Vary", "Accept-Encoding")
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		var gz bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
		_, _ = zw.Write(body)
		_ = zw.Close()
		body = gz.Bytes()
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// acceptsGzip is whether an Accept-Encoding value allows gzip: listed without
// q=0, or not listed and * is, without q=0 (a listed gzip wins over *).
func acceptsGzip(header string) bool {
	star := false
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(part, ";")
		coding := strings.ToLower(strings.TrimSpace(fields[0]))
		if coding != "gzip" && coding != "*" {
			continue
		}
		q := 1.0
		for _, f := range fields[1:] {
			if k, v, ok := strings.Cut(strings.TrimSpace(f), "="); ok && strings.ToLower(k) == "q" {
				if n, err := strconv.ParseFloat(v, 64); err == nil {
					q = n
				}
			}
		}
		if coding == "gzip" {
			return q > 0
		}
		star = q > 0
	}
	return star
}
