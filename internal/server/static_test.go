package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
)

func TestStaticHoldsBuildTagOnHeadAtStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := static(fstest.MapFS{"index.html": {Data: []byte("<p>v1")}, "boot.js": {Data: []byte(`import("/app.js")`)}})
		etag := func(method, path string) string {
			t.Helper()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			if w.Code != http.StatusOK {
				t.Fatalf("%s %s: status %d", method, path, w.Code)
			}
			return w.Header().Get("ETag")
		}
		probes := []string{"/boot.js", "/"} // the page's deploy check, and older pages'
		for _, p := range probes {
			if got := etag(http.MethodHead, p); got != "" {
				t.Fatalf("HEAD %s at start: etag %q, want none", p, got)
			}
		}
		tag := etag(http.MethodGet, "/")
		if tag == "" {
			t.Fatal("GET / at start: no etag, browsers could not revalidate")
		}
		time.Sleep(tagHold)
		for _, p := range probes {
			if got := etag(http.MethodHead, p); got != tag {
				t.Fatalf("HEAD %s after the hold: etag %q, want %q", p, got, tag)
			}
		}
	})
}
