package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
)

func TestStaticHoldsBuildTagAtStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		js := strings.Repeat(`import("/app.js");`, 20) // long enough that both files are also kept gzipped
		h := static(fstest.MapFS{"index.html": {Data: []byte(strings.Repeat("<p>v1", 20))}, "boot.js": {Data: []byte(js)}})
		serve := func(req string, gzip bool) *httptest.ResponseRecorder {
			t.Helper()
			method, path, _ := strings.Cut(req, " ")
			r := httptest.NewRequest(method, path, nil)
			if gzip {
				r.Header.Set("Accept-Encoding", "gzip")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s (gzip %v): status %d", req, gzip, w.Code)
			}
			return w
		}
		// The page's deploy check, the GET a CDN such as Cloudflare turns it into, and older pages' check.
		probes := []string{"HEAD /boot.js", "GET /boot.js", "HEAD /"}
		for _, p := range probes {
			for _, gzip := range []bool{false, true} {
				if got := serve(p, gzip).Header().Get("ETag"); got != "" {
					t.Fatalf("%s (gzip %v) at start: etag %q, want none", p, gzip, got)
				}
			}
		}
		if w := serve("GET /boot.js", true); w.Body.String() != js || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("GET /boot.js at start: Content-Encoding %q, body %q, want the plain file", w.Header().Get("Content-Encoding"), w.Body)
		}
		tag := serve("GET /", false).Header().Get("ETag")
		if tag == "" {
			t.Fatal("GET / at start: no etag, browsers could not revalidate")
		}
		time.Sleep(tagHold)
		for _, p := range probes {
			for _, gzip := range []bool{false, true} {
				want := tag
				if gzip {
					want = strings.TrimSuffix(tag, `"`) + `-gz"`
				}
				if got := serve(p, gzip).Header().Get("ETag"); got != want {
					t.Fatalf("%s (gzip %v) after the hold: etag %q, want %q", p, gzip, got, want)
				}
			}
		}
	})
}
