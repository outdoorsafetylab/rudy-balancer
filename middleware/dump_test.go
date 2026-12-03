package middleware

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"testing"

	"service/config"
	"service/log"
)

func TestRedact(t *testing.T) {
	h := http.Header{}
	h.Set("X-Forwarded-For", "203.0.113.7")
	h.Set("Forwarded", "for=203.0.113.7")
	h.Set("X-Real-Ip", "203.0.113.7")
	h.Set("X-Envoy-External-Address", "203.0.113.7")
	h.Set("User-Agent", "wadi/7.03")
	out := redact(h)
	for _, k := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip", "X-Envoy-External-Address"} {
		if out.Get(k) != "" {
			t.Errorf("%s not redacted", k)
		}
	}
	if out.Get("User-Agent") != "wadi/7.03" {
		t.Error("other headers must be kept")
	}
	if h.Get("X-Forwarded-For") == "" {
		t.Error("redact must not modify the request's own headers")
	}
}

// A gzipped JSON response (the balancer's style) is dumped without its body
// rather than failing; a plain JSON one keeps its body.
func TestDumpEncodedBody(t *testing.T) {
	if err := config.Init("docker"); err != nil {
		t.Fatal(err)
	}
	if err := log.Init(); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(`{"version":8}`))
	_ = zw.Close()
	for _, c := range []struct {
		encoding string
		body     []byte
	}{{"gzip", gz.Bytes()}, {"", []byte(`{"version":8}`)}} {
		d := &responseDumper{w: httptest.NewRecorder()}
		d.Header().Set("Content-Type", "application/json")
		if c.encoding != "" {
			d.Header().Set("Content-Encoding", c.encoding)
		}
		d.WriteHeader(http.StatusOK)
		_, _ = d.Write(c.body)
		if err := dump(httptest.NewRequest("GET", "/v1/style/style.json", nil), nil, d); err != nil {
			t.Errorf("Content-Encoding %q: %v", c.encoding, err)
		}
	}
}
