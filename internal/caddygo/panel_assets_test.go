package caddygo

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanelAssetEncodingAndRevalidation(t *testing.T) {
	handler := testManager(t).handler()
	get := func(encoding, etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		r.Header.Set("Accept-Encoding", encoding)
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	plain := get("gzip;q=0, *;q=1", "")
	compressed := get("br, gzip;q=0.8", "")
	if plain.Code != 200 || plain.Header().Get("Content-Encoding") != "" ||
		compressed.Code != 200 || compressed.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("unexpected encoding negotiation")
	}
	reader, err := gzip.NewReader(compressed.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(body, plain.Body.Bytes()) {
		t.Fatal("gzip response differs from the original asset", err)
	}
	tag := compressed.Header().Get("ETag")
	if tag == "" || tag == plain.Header().Get("ETag") || compressed.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatal("compressed and uncompressed assets need distinct cache validators")
	}
	if w := get("gzip", tag); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("revalidation returned %d and %d bytes", w.Code, w.Body.Len())
	}
	if w := get("identity", tag); w.Code != http.StatusOK {
		t.Fatalf("a gzip validator also matched an identity response: %d", w.Code)
	}
}
