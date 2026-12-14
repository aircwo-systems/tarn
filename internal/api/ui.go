//go:build !lite

package api

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

//go:embed all:ui-dist
var uiFS embed.FS

const htmlToServe = "200.html"

var bootTime = time.Now()

func (s *Server) registerUIRoutes(mux *http.ServeMux) {
	if !s.cfg.UIEnabled {
		return
	}
	strippedFS, err := fs.Sub(uiFS, "ui-dist")
	if err != nil {
		log.Printf("[ui] failed to locate embedded assets: %v", err)
		return
	}
	handler := newUIHandler(strippedFS)
	s.ui = handler
	for _, pattern := range [...]string{"/", "GET /favicon.svg", "GET /favicon.ico", "GET /_app/"} {
		mux.Handle(pattern, handler)
	}
}

func newUIHandler(static fs.FS) http.Handler {
	log.Printf("[ui] serving dashboard assets from embedded filesystem")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, prefix := range [...]string{"/2015-03-31/", "/_tarn/", "/v2", "/_apigateway"} {
			if strings.HasPrefix(r.URL.Path, prefix) {
				http.NotFound(w, r)
				return
			}
		}
		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath == "." || cleanPath == "" {
			cleanPath = htmlToServe
		} else if cleanPath == "favicon.ico" {
			cleanPath = "favicon.svg"
		}

		file, gzipped, err := openUIAsset(static, cleanPath)
		if err != nil {
			cleanPath = htmlToServe
			if file, gzipped, err = openUIAsset(static, htmlToServe); err != nil {
				http.Error(w, "UI "+htmlToServe+" not found", http.StatusNotFound)
				return
			}
		}
		defer file.Close()

		seeker, ok := file.(io.ReadSeeker)
		if !ok {
			http.Error(w, "File does not support seeking", http.StatusInternalServerError)
			return
		}
		if strings.HasPrefix(cleanPath, "_app/immutable/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		if !gzipped {
			http.ServeContent(w, r, cleanPath, bootTime, seeker)
			return
		}
		w.Header().Set("Vary", "Accept-Encoding")
		if ctype := mime.TypeByExtension(path.Ext(cleanPath)); ctype != "" {
			w.Header().Set("Content-Type", ctype)
		}
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("Content-Encoding", "gzip")
			http.ServeContent(w, r, cleanPath, bootTime, seeker)
			return
		}
		zr, err := gzip.NewReader(seeker)
		if err != nil {
			http.Error(w, "UI asset is corrupt", http.StatusInternalServerError)
			return
		}
		body, err := io.ReadAll(zr)
		if err != nil {
			http.Error(w, "UI asset is corrupt", http.StatusInternalServerError)
			return
		}
		http.ServeContent(w, r, cleanPath, bootTime, bytes.NewReader(body))
	})
}

func openUIAsset(static fs.FS, name string) (fs.File, bool, error) {
	if f, err := static.Open(name); err == nil {
		return f, false, nil
	}
	f, err := static.Open(name + ".gz")
	return f, err == nil, err
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		coding, params, _ := strings.Cut(part, ";")
		if coding = strings.TrimSpace(coding); !strings.EqualFold(coding, "gzip") && coding != "*" {
			continue
		}
		q, found := strings.CutPrefix(strings.TrimSpace(params), "q=")
		if !found {
			return true
		}
		weight, err := strconv.ParseFloat(strings.TrimSpace(q), 64)
		return err == nil && weight > 0
	}
	return false
}
