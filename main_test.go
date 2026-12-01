package main

import (
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestSPAServesIndexForPagePaths(t *testing.T) {
	web := fstest.MapFS{
		"index.html":    {Data: []byte("app")},
		"assets/app.js": {Data: []byte("js")},
	}
	for p, want := range map[string]int{
		"/":                 200,
		"/ria":              200,
		"/ria/42":           200,
		"/rooms/abc":        200,
		"/assets/app.js":    200,
		"/assets/gone.js":   404,
		"/api/nope":         404,
		"/favicon-gone.svg": 404,
	} {
		w := httptest.NewRecorder()
		spa(web).ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != want {
			t.Errorf("GET %s = %d, want %d", p, w.Code, want)
		}
		if want == 200 && p != "/assets/app.js" && w.Body.String() != "app" {
			t.Errorf("GET %s body %q, want index.html", p, w.Body)
		}
	}
}
