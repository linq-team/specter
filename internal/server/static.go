package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

var compressible = map[string]bool{".json": true, ".js": true, ".mjs": true, ".css": true, ".html": true, ".svg": true}

// tagHold keeps the build tag off /boot.js (and HEAD /, which older pages check) for a pod's first minute,
// on GET too since CDNs such as Cloudflare turn a HEAD for a script into a GET. Open pages reload when it
// shows a new tag, and in a rollout the old pod still answers some requests for a few seconds: a reload
// then would mix the two builds' files. Pod Ready, preStop 5s and Shutdown up to 10s fit well inside it.
const tagHold = time.Minute

// static serves the embedded page. Each file's references to the build's own files carry ?v=<build tag>,
// so a URL names one build's file and caches may keep it for good, while the page itself and unversioned
// requests (the deploy check, pages of older builds) are private, no-cache with the build's ETag: browsers
// revalidate each load, and an open page reloads when the tag changes.
func static(files fs.FS) http.Handler {
	server := http.FileServerFS(files)
	tag, body, gz := assets(files)
	v := strings.Trim(tag, `"`)
	gzTag := strings.TrimSuffix(tag, `"`) + `-gz"` // distinct, so a cached identity copy never validates as gzip
	started := time.Now()
	isFile := func(name string) bool {
		fi, err := fs.Stat(files, name)
		return err == nil && !fi.IsDir()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Accept-Encoding")
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		held := false
		switch q := r.URL.Query(); {
		case !q.Has("v") || name == "index.html": // the page itself is always revalidated
			w.Header().Set("Cache-Control", "private, no-cache")
			held = (name == "boot.js" || r.Method == http.MethodHead && name == "index.html") && time.Since(started) < tagHold
		case q.Get("v") == v && isFile(name):
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case name == "boot.js":
			// The entry script of another build's page, asked of this pod during a rollout. A 404 would leave
			// that page nothing to retry with, so it gets this build's, which sees that the ?v= is not its own,
			// loads nothing and reloads the page once a server answers. No cache may keep it under that URL.
			w.Header().Set("Cache-Control", "no-store")
		default:
			// Another build's file, asked of this pod during a rollout, or no file. No cache may keep this
			// answer under that URL, and boot.js reloads the page once a server answers.
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		// .../index.html is left to the file server, which redirects it to the directory.
		redirect := strings.HasSuffix(r.URL.Path, "/index.html")
		if !held { // held: uncompressed and no ETag, so open pages neither reload nor take this as a settled build
			if b, ok := gz[name]; ok && !redirect && acceptsGzip(r.Header.Get("Accept-Encoding")) {
				w.Header().Set("ETag", gzTag)
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
				http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
				return
			}
			w.Header().Set("ETag", tag)
		}
		if b, ok := body[name]; ok && !redirect {
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
			return
		}
		server.ServeHTTP(w, r)
	})
}

// assets hashes every file as written into the build tag, so it changes exactly when the page does and is
// the same on every pod of a build. Then it versions each text file's references (body holds the files
// that changed) and gzips each text file once, keeping the result only when it saves more than 10%.
func assets(files fs.FS) (tag string, body, gz map[string][]byte) {
	h, text, refs := sha256.New(), map[string]string{}, []string{}
	_ = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error { // embedded files always read
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		h.Write([]byte(name))
		h.Write(b)
		refs = append(refs, `"/`+name+`"`)
		if compressible[path.Ext(name)] {
			text[name] = string(b)
		}
		return nil
	})
	tag = `"` + hex.EncodeToString(h.Sum(nil)[:12]) + `"`
	// Only a double-quoted absolute path of a file in the build, as the page and its modules write them.
	pairs := make([]string, 0, 2*len(refs))
	for _, ref := range refs {
		pairs = append(pairs, ref, strings.TrimSuffix(ref, `"`)+"?v="+strings.Trim(tag, `"`)+`"`)
	}
	versioned := strings.NewReplacer(pairs...)
	body, gz = map[string][]byte{}, map[string][]byte{}
	for name, s := range text {
		b := []byte(versioned.Replace(s))
		if len(b) != len(s) {
			body[name] = b
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		zw.Write(b)
		zw.Close()
		if buf.Len() < len(b)*9/10 {
			gz[name] = buf.Bytes()
		}
	}
	return tag, body, gz
}

// acceptsGzip reports whether an Accept-Encoding header lists gzip without q=0.
func acceptsGzip(h string) bool {
	for part := range strings.SplitSeq(h, ",") {
		coding, params, _ := strings.Cut(part, ";")
		if strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			v, hasQ := strings.CutPrefix(strings.TrimSpace(params), "q=")
			q, err := strconv.ParseFloat(v, 64)
			return !hasQ || err == nil && q > 0
		}
	}
	return false
}
