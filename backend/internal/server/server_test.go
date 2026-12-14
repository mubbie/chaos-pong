package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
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
	// A missing asset (a stale page asking for an old build's file) must
	// not be cached for a year: the file may exist after the next deploy.
	// net/http drops Cache-Control from its own error replies only by
	// default; this setting turns that off.
	t.Setenv("GODEBUG", "httpservecontentkeepheaders=1")
	if rec := get("/assets/index-old999.js"); rec.Code != http.StatusNotFound || strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("missing asset: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	if rec := get("/assets"); strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("assets directory: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

// After a rollback the older index.html has an older modification time, so
// revalidating by date would keep a newer cached page whose asset hashes no
// longer exist. Revalidation is by content instead.
func TestIndexRevalidatesByContent(t *testing.T) {
	newer, older := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(newer, "index.html"), []byte(`<script src="/assets/index-new.js">`), 0o644)
	os.WriteFile(filepath.Join(older, "index.html"), []byte(`<script src="/assets/index-old.js">`), 0o644)
	past := time.Now().Add(-24 * time.Hour)
	os.Chtimes(filepath.Join(older, "index.html"), past, past)

	rec := httptest.NewRecorder()
	staticHandler(newer).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	etag := rec.Header().Get("ETag")
	if rec.Code != 200 || etag == "" || rec.Header().Get("Last-Modified") != "" {
		t.Fatalf("index: %d etag=%q last-modified=%q", rec.Code, etag, rec.Header().Get("Last-Modified"))
	}

	// Same content: not modified.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	staticHandler(newer).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("unchanged index: %d", rec.Code)
	}

	// Rolled back: the browser's copy is newer by date but different.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("If-None-Match", etag)
	req.Header.Set("If-Modified-Since", time.Now().UTC().Format(http.TimeFormat))
	rec = httptest.NewRecorder()
	staticHandler(older).ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "index-old.js") {
		t.Fatalf("rolled-back index not served: %d %s", rec.Code, rec.Body)
	}
}

type fakeStats struct{ healthy bool }

func (fakeStats) ClientCount() int             { return 1 }
func (fakeStats) ActiveRoomCount() int         { return 1 }
func (fakeStats) QueueSize() int               { return 0 }
func (f fakeStats) Healthy(time.Duration) bool { return f.healthy }

func TestHealthReflectsLobby(t *testing.T) {
	for _, healthy := range []bool{true, false} {
		r := mux.NewRouter()
		setupRoutes(r, nil, nil, fakeStats{healthy}, &config.Config{StaticDir: t.TempDir()})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		want := http.StatusOK
		if !healthy {
			want = http.StatusServiceUnavailable
		}
		if rec.Code != want {
			t.Fatalf("healthy=%v: status %d", healthy, rec.Code)
		}
	}
}

func TestStatsAreNotCached(t *testing.T) {
	rec := httptest.NewRecorder()
	handleStats(fakeStats{true})(rec, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("stats Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
}
