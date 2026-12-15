package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusNoContent)
		case "/moved":
			http.Redirect(w, r, "/health", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for path, want := range map[string]string{"/health": "204\n", "/moved": "302\n", "/missing": "404\n"} {
		var out bytes.Buffer
		if err := get(srv.URL+path, &out); err != nil || out.String() != want {
			t.Errorf("%s: %q, %v; want %q", path, out.String(), err, want)
		}
	}
	for _, u := range []string{"https://example.com/", "file:///etc/passwd", "http://", "::"} {
		if err := get(u, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: no error", u)
		}
	}
}
