package main

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

func newWebHandler(api http.Handler, root string) (http.Handler, error) {
	if root == "" {
		return api, nil
	}
	files := os.DirFS(root)
	index, err := fs.Stat(files, "index.html")
	if err != nil || !index.Mode().IsRegular() {
		return nil, errors.New("KERN_WEB_ROOT must contain index.html")
	}
	static := http.FileServerFS(files)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/healthz" || strings.HasPrefix(request.URL.Path, "/api/") {
			api.ServeHTTP(writer, request)
			return
		}
		setWebSecurityHeaders(writer)
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			writer.Header().Set("Allow", "GET, HEAD")
			writer.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		filePath := strings.TrimPrefix(path.Clean(request.URL.Path), "/")
		if filePath == "." {
			filePath = "index.html"
		}
		if info, statErr := fs.Stat(files, filePath); statErr == nil && info.Mode().IsRegular() {
			setWebCacheHeader(writer, filePath)
			static.ServeHTTP(writer, request)
			return
		}
		if strings.HasPrefix(filePath, "assets/") || path.Ext(filePath) != "" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Cache-Control", "no-store")
		request.URL.Path = "/"
		static.ServeHTTP(writer, request)
	}), nil
}

func setWebSecurityHeaders(writer http.ResponseWriter) {
	writer.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https: http:; connect-src 'self' https:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'; worker-src 'self'; manifest-src 'self'")
	writer.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	writer.Header().Set("Referrer-Policy", "no-referrer")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
}

func setWebCacheHeader(writer http.ResponseWriter, filePath string) {
	if filePath == "manifest.webmanifest" {
		writer.Header().Set("Content-Type", "application/manifest+json")
	}
	switch {
	case filePath == "index.html" || filePath == "sw.js" || filePath == "manifest.webmanifest":
		writer.Header().Set("Cache-Control", "no-cache")
	case strings.HasPrefix(filePath, "assets/"):
		writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		writer.Header().Set("Cache-Control", "public, max-age=86400")
	}
}
