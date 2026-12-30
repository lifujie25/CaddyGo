package caddygo

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type panelAsset struct {
	name           string
	body, gzipBody []byte
	etag, gzipETag string
}

// Compress the embedded text assets once so page loads reuse both the bytes
// and cache validators. Images and other files use the normal file server.
var panelFiles = sync.OnceValue(func() http.Handler {
	public, _ := fs.Sub(assets, "public")
	files := http.FileServer(http.FS(public))
	textAssets := make(map[string]panelAsset)
	for _, path := range []string{"/", "/styles.css", "/app.js", "/sw.js"} {
		name := strings.TrimPrefix(path, "/")
		if name == "" {
			name = "index.html"
		}
		body, err := fs.ReadFile(public, name)
		if err != nil {
			continue
		}
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		_, _ = writer.Write(body)
		_ = writer.Close()
		textAssets[path] = panelAsset{
			name: name, body: body, gzipBody: compressed.Bytes(),
			etag: fmt.Sprintf("%x", sha256.Sum256(body)), gzipETag: fmt.Sprintf("%x", sha256.Sum256(compressed.Bytes())),
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asset, ok := textAssets[r.URL.Path]
		if !ok || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			files.ServeHTTP(w, r)
			return
		}
		headers := w.Header()
		headers.Add("Vary", "Accept-Encoding")
		body, etag := asset.body, asset.etag
		if acceptsPanelGzip(r.Header.Values("Accept-Encoding")) {
			headers.Set("Content-Encoding", "gzip")
			body, etag = asset.gzipBody, asset.gzipETag
		}
		headers.Set("ETag", `"`+etag+`"`)
		http.ServeContent(w, r, asset.name, time.Time{}, bytes.NewReader(body))
	})
})

func acceptsPanelGzip(values []string) bool {
	var wildcard bool
	for _, value := range values {
		for _, entry := range strings.Split(value, ",") {
			coding, params, err := mime.ParseMediaType(entry)
			if err != nil {
				continue
			}
			accepted := true
			if raw, ok := params["q"]; ok {
				quality, err := strconv.ParseFloat(raw, 64)
				accepted = err == nil && quality > 0 && quality <= 1
			}
			switch coding {
			case "gzip":
				return accepted
			case "*":
				wildcard = accepted
			}
		}
	}
	return wildcard
}
