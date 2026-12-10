package site

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var embedded embed.FS

func Handler() http.Handler {
	files, err := fs.Sub(embedded, "dist")
	if err != nil {
		return missingBuildHandler()
	}
	return handlerFromFS(files)
}

func missingBuildHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "frontend assets are not built; run the frontend build", http.StatusServiceUnavailable)
	})
}

func handlerFromFS(files fs.FS) http.Handler {
	if _, err := fs.Stat(files, "200.html"); err != nil {
		return missingBuildHandler()
	}
	static := http.FileServer(http.FS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name != "." {
			if _, err := fs.Stat(files, name); err == nil {
				static.ServeHTTP(w, r)
				return
			}
		}
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		fallback := r.Clone(r.Context())
		fallback.URL.Path = "/200.html"
		static.ServeHTTP(w, fallback)
	})
}
