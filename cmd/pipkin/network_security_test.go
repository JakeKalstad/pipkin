package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderDoesNotReplaySecretsOnRedirect(t *testing.T) {
	called := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	req, _ := http.NewRequest("POST", redirect.URL, strings.NewReader("private source"))
	req.Header.Set("x-api-key", "secret")
	res, err := providerHTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if called || res.StatusCode != 307 {
		t.Fatal("redirect was followed")
	}
}
func TestLocalWebHostRebinding(t *testing.T) {
	h := localWebHost("127.0.0.1:8787", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, tc := range []struct {
		host string
		want int
	}{{"localhost:8787", 204}, {"127.0.0.1:8787", 204}, {"[::1]:8787", 204}, {"attacker.example:8787", 403}, {"localhost:9999", 403}} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = tc.host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: %d", tc.host, w.Code)
		}
	}
}
func TestBoundedProviderJSON(t *testing.T) {
	var out map[string]any
	if err := decodeBoundedJSON(strings.NewReader(`{"a":1}`+strings.Repeat(" ", 20)), &out, 10); err == nil {
		t.Fatal("oversize response accepted")
	}
	if err := decodeBoundedJSON(strings.NewReader(`{"a":1}`), &out, 10); err != nil {
		t.Fatal(err)
	}
}
func TestRejectCredentialsInAPIURL(t *testing.T) {
	for _, s := range []string{"https://user:pass@example.com/v1", "https://example.com/v1?secret=x", "https://example.com/v1#fragment"} {
		if validateAPIURL(s) == nil {
			t.Errorf("accepted %s", s)
		}
	}
}
