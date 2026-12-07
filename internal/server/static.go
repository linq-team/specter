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

// static serves the embedded page. Embedded files have no mod time, so every response is private, no-cache
// with the build's ETag: browsers revalidate each load, and an open page reloads when the tag changes.
func static(files fs.FS) http.Handler {
	server := http.FileServerFS(files)
	tag, gz := assets(files)
	gzTag := strings.TrimSuffix(tag, `"`) + `-gz"` // distinct, so a cached identity copy never validates as gzip
	started := time.Now()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// private: a CDN may rewrite plain no-cache into a long browser TTL (Cloudflare's Browser Cache TTL does),
		// and stale cached modules after a deploy would run old code or mix two builds.
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("Vary", "Accept-Encoding")
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if (name == "boot.js" || r.Method == http.MethodHead && name == "index.html") && time.Since(started) < tagHold {
			server.ServeHTTP(w, r) // uncompressed and no ETag, so open pages neither reload nor take this as a settled build
			return
		}
		// .../index.html is left to the file server, which redirects it to the directory.
		if b, ok := gz[name]; ok && !strings.HasSuffix(r.URL.Path, "/index.html") && acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("ETag", gzTag)
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
			return
		}
		w.Header().Set("ETag", tag)
		server.ServeHTTP(w, r)
	})
}

// assets hashes every file into the build tag, so it changes exactly when the page does, and gzips
// each compressible file once, keeping the result only when it saves more than 10%.
func assets(files fs.FS) (tag string, gz map[string][]byte) {
	h, gz := sha256.New(), map[string][]byte{}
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
		if compressible[path.Ext(name)] {
			var buf bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
			zw.Write(b)
			zw.Close()
			if buf.Len() < len(b)*9/10 {
				gz[name] = buf.Bytes()
			}
		}
		return nil
	})
	return `"` + hex.EncodeToString(h.Sum(nil)[:12]) + `"`, gz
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
