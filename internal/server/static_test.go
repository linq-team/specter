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
		h := static(fstest.MapFS{"index.html": {Data: []byte("<p>v1")}})
		etag := func(method string) string {
			t.Helper()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, "/", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("%s /: status %d", method, w.Code)
			}
			return w.Header().Get("ETag")
		}
		if got := etag(http.MethodHead); got != "" {
			t.Fatalf("HEAD / at start: etag %q, want none", got)
		}
		tag := etag(http.MethodGet)
		if tag == "" {
			t.Fatal("GET / at start: no etag, browsers could not revalidate")
		}
		time.Sleep(tagHold)
		if got := etag(http.MethodHead); got != tag {
			t.Fatalf("HEAD / after the hold: etag %q, want %q", got, tag)
		}
	})
}
