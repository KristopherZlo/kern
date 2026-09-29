package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebHandlerServesAssetsAndRoutes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("<main>Kern</main>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "assets", "app.js"), []byte("export {}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.webmanifest"), []byte(`{"name":"Kern"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	api := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusNoContent) })
	handler, err := newWebHandler(api, root)
	if err != nil {
		t.Fatal(err)
	}
	asset := httptest.NewRecorder()
	handler.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	policy := asset.Header().Get("Content-Security-Policy")
	if asset.Code != http.StatusOK || asset.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || !strings.Contains(policy, "connect-src 'self' https:") {
		t.Fatalf("asset response is %d with headers %#v", asset.Code, asset.Header())
	}
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/conversation/123", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Kern") || page.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("page response is %d with headers %#v and body %q", page.Code, page.Header(), page.Body.String())
	}
	missingAsset := httptest.NewRecorder()
	handler.ServeHTTP(missingAsset, httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil))
	if missingAsset.Code != http.StatusNotFound {
		t.Fatalf("missing asset status is %d", missingAsset.Code)
	}
	manifest := httptest.NewRecorder()
	handler.ServeHTTP(manifest, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if manifest.Code != http.StatusOK || manifest.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest response is %d with headers %#v", manifest.Code, manifest.Header())
	}
	apiResponse := httptest.NewRecorder()
	handler.ServeHTTP(apiResponse, httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil))
	if apiResponse.Code != http.StatusNoContent {
		t.Fatalf("API status is %d", apiResponse.Code)
	}
}

func TestWebHandlerRequiresIndex(t *testing.T) {
	if _, err := newWebHandler(http.NotFoundHandler(), t.TempDir()); err == nil {
		t.Fatal("missing index was accepted")
	}
}
