package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mubbie/chaos-pong/backend/internal/config"
)

func TestServerHasHeaderTimeout(t *testing.T) {
	srv := New(nil, nil, nil, &config.Config{StaticDir: "."})
	if srv.ReadHeaderTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatal("slow clients can hold connections open indefinitely")
	}
}

func TestStaticHandler(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "assets"), 0o755)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>"), 0o644)
	os.WriteFile(filepath.Join(dir, "assets", "index-abc123.js"), []byte("js"), 0o644)
	h := staticHandler(dir)

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	if rec := get("/assets/index-abc123.js"); rec.Code != 200 || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get("/"); rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get("/assets/"); rec.Code != http.StatusNotFound {
		t.Fatalf("directory listing served: %d %s", rec.Code, rec.Body)
	}
}
