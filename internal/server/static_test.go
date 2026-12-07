package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/linq-team/specter/web"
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

func TestAssetsVersionOwnFiles(t *testing.T) {
	t.Parallel()
	js := strings.Repeat(`import("/app.js"); fetch("/config.json");`, 20) // long enough to be kept gzipped
	page := `<link href="/style.css"><script src="/boot.js"></script><a href="/?kiosk=1">"/style.css.map" "/nope.js"`
	files := fstest.MapFS{
		"index.html":         {Data: []byte(page)},
		"boot.js":            {Data: []byte(js)},
		"app.js":             {Data: []byte(`import "/vendor/lib/lib.mjs";`)},
		"style.css":          {Data: []byte("a{}")},
		"vendor/lib/lib.mjs": {Data: []byte("export {};")},
		"logo.png":           {Data: []byte(`"/app.js"`)}, // not text: never rewritten
	}
	tag, body, gz := assets(files)
	v := "?v=" + strings.Trim(tag, `"`)
	want := map[string]string{
		"index.html": `<link href="/style.css` + v + `"><script src="/boot.js` + v + `"></script><a href="/?kiosk=1">"/style.css.map" "/nope.js"`,
		"boot.js":    strings.ReplaceAll(js, `"/app.js"`, `"/app.js`+v+`"`),
		"app.js":     `import "/vendor/lib/lib.mjs` + v + `";`,
	}
	if len(body) != len(want) {
		t.Fatalf("rewrote %d files, want %d: %q", len(body), len(want), body)
	}
	for name, w := range want {
		if string(body[name]) != w {
			t.Errorf("%s:\n got %s\nwant %s", name, body[name], w)
		}
	}
	if len(gz) == 0 {
		t.Fatal("nothing gzipped")
	}
	for name, z := range gz {
		zr, err := gzip.NewReader(bytes.NewReader(z))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(zr)
		if w, ok := body[name]; ok && !bytes.Equal(got, w) || !ok && !bytes.Equal(got, files[name].Data) {
			t.Errorf("gzip of %s is not the file served plain", name)
		}
	}
	// Every pod of a build must name it alike, and another build differently.
	if again, _, _ := assets(files); again != tag {
		t.Fatalf("tag %s, then %s", tag, again)
	}
	files["style.css"] = &fstest.MapFile{Data: []byte("b{}")}
	if other, _, _ := assets(files); other == tag {
		t.Fatal("tag did not change with content")
	}
}

func TestStaticServesByVersion(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{
		"index.html":     {Data: []byte(`<script src="/boot.js"></script>`)},
		"boot.js":        {Data: []byte(`import("/app.js");`)},
		"app.js":         {Data: []byte("1")},
		"vendor/lib.mjs": {Data: []byte("2")},
	}
	h := static(files)
	tag, _, _ := assets(files)
	v := strings.Trim(tag, `"`)
	page, boot := `<script src="/boot.js?v=`+v+`"></script>`, `import("/app.js?v=`+v+`");`
	for _, c := range []struct {
		path, cache string
		code        int
		body        string
	}{
		{"/app.js?v=" + v, "public, max-age=31536000, immutable", http.StatusOK, "1"},
		{"/vendor/lib.mjs?v=" + v, "public, max-age=31536000, immutable", http.StatusOK, "2"},
		{"/app.js?v=0123abcd", "no-store", http.StatusNotFound, ""}, // another build's
		{"/app.js?v=", "no-store", http.StatusNotFound, ""},
		{"/app.js", "private, no-cache", http.StatusOK, "1"},
		// Another build's entry script gets this build's, which loads nothing when its ?v= differs.
		{"/boot.js?v=0123abcd", "no-store", http.StatusOK, boot},
		{"/boot.js?v=" + v, "public, max-age=31536000, immutable", http.StatusOK, boot},
		{"/nope.js?v=" + v, "no-store", http.StatusNotFound, ""},
		{"/vendor/?v=" + v, "no-store", http.StatusNotFound, ""}, // not a file: no listing kept for a year
		// The page itself, whatever its query.
		{"/?kiosk=1", "private, no-cache", http.StatusOK, page},
		{"/?v=" + v, "private, no-cache", http.StatusOK, page},
		{"/?v=0123abcd", "private, no-cache", http.StatusOK, page},
		{"/index.html?v=" + v, "private, no-cache", http.StatusMovedPermanently, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", c.path, nil))
		if w.Code != c.code || w.Header().Get("Cache-Control") != c.cache {
			t.Errorf("%s: %d %q, want %d %q", c.path, w.Code, w.Header().Get("Cache-Control"), c.code, c.cache)
		}
		if c.code == http.StatusOK && (w.Header().Get("ETag") != tag || w.Body.String() != c.body) {
			t.Errorf("%s: etag %q body %q, want %q %q", c.path, w.Header().Get("ETag"), w.Body, tag, c.body)
		}
	}
}

// The shipped page: every module, script and stylesheet it loads is versioned, and nothing else changed.
func TestShippedPageIsVersioned(t *testing.T) {
	t.Parallel()
	tag, body, _ := assets(web.FS)
	v := "?v=" + strings.Trim(tag, `"`)
	unversioned := regexp.MustCompile(`(from |import\(|src=|href=|setWorkerUrl\()"/[^"?]*"`)
	if len(body) == 0 || !bytes.Contains(body["index.html"], []byte(`src="/boot.js`+v+`"`)) {
		t.Fatalf("index.html not versioned: %s", body["index.html"])
	}
	_ = fs.WalkDir(web.FS, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !compressible[path.Ext(name)] {
			return err
		}
		orig, _ := fs.ReadFile(web.FS, name)
		b, ok := body[name]
		if !ok {
			b = orig
		}
		if got := strings.ReplaceAll(string(b), v, ""); got != string(orig) {
			t.Errorf("%s: changed beyond adding %s", name, v)
		}
		if m := unversioned.FindAll(b, -1); m != nil {
			t.Errorf("%s: unversioned %q (a path not in web/?)", name, m)
		}
		return nil
	})
}
