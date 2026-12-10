package site

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandlerServesFallbackForClientRoutes(t *testing.T) {
	files := fstest.MapFS{
		"200.html":      &fstest.MapFile{Data: []byte("spa shell")},
		"assets/app.js": &fstest.MapFile{Data: []byte("bundle")},
	}
	handler := handlerFromFS(files)

	for _, test := range []struct {
		path string
		want string
		code int
	}{
		{path: "/", want: "spa shell", code: http.StatusOK},
		{path: "/projects", want: "spa shell", code: http.StatusOK},
		{path: "/assets/app.js", want: "bundle", code: http.StatusOK},
		{path: "/assets/missing.js", code: http.StatusNotFound},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, test.path, nil))
		if recorder.Code != test.code {
			t.Errorf("GET %s status = %d, want %d", test.path, recorder.Code, test.code)
		}
		if test.want != "" && recorder.Body.String() != test.want {
			t.Errorf("GET %s body = %q, want %q", test.path, recorder.Body.String(), test.want)
		}
	}
}
func TestHandlerReportsMissingBuild(t *testing.T) {
	handler := handlerFromFS(fstest.MapFS{".gitkeep": &fstest.MapFile{}})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
}

func TestEmbeddedBuildContainsSPAFallback(t *testing.T) {
	recorder := httptest.NewRecorder()
	Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/projects", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("embedded SPA status = %d, want %d; run npm build first", recorder.Code, http.StatusOK)
	}
	if !strings.Contains(recorder.Body.String(), "/_app/immutable/entry/start.") {
		t.Fatal("embedded SPA fallback does not reference its client entry")
	}
}
