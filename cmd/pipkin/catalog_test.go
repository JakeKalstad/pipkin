package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const catalogFixture = `{"anthropic":{"name":"Anthropic","models":{"claude-test":{"id":"claude-test","name":"Test","modalities":{"input":["text"],"output":["text"]},"limit":{"context":200000,"output":10000},"cost":{"input":3,"output":15,"cache_read":0.3,"cache_write":3.75}}}}}`

func TestCatalogRefreshAndRates(t *testing.T) {
	t.Setenv("PIPKIN_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Error("credential leaked")
		}
		fmt.Fprint(w, catalogFixture)
	}))
	defer s.Close()
	c, e := refreshCatalog(context.Background(), s.Client(), s.URL, catalogPath())
	if e != nil {
		t.Fatal(e)
	}
	c, e = readCatalog(catalogPath())
	if e != nil {
		t.Fatal(e)
	}
	cfg := Config{Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1", Model: "claude-test", catalog: &c}
	r, ok := ratesFor(cfg)
	if !ok || r.Input != 3 || r.CacheWrite != 3.75 {
		t.Fatalf("rates: %+v %v", r, ok)
	}
	cfg.BaseURL = "http://localhost:8000/v1"
	if _, ok = ratesFor(cfg); ok {
		t.Fatal("gateway inherited direct pricing")
	}
	cfg.BaseURL = "https://api.anthropic.com/v1"
	cfg.TokenPrices = map[string]TokenRates{"anthropic/claude-test": {Input: 10, Output: 20, CacheRead: 1, CacheWrite: 12}}
	if r, _ = ratesFor(cfg); r.Input != 10 {
		t.Fatal("manual rate not preferred")
	}
	cfg.TokenPrices = nil
	c.FetchedAt = time.Now().Add(-25 * time.Hour)
	if _, ok = ratesFor(cfg); ok {
		t.Fatal("stale prices accepted")
	}
	m := c.Providers["anthropic"].Models["claude-test"]
	delete(m.Cost, "cache_write")
	if _, ok = catalogRates(m); ok {
		t.Fatal("missing price treated as zero")
	}
	m.Cost["cache_write"] = json.RawMessage(`3.75`)
	m.Cost["tiers"] = json.RawMessage(`[]`)
	if _, ok = catalogRates(m); ok {
		t.Fatal("conditional prices flattened")
	}
}
func TestCatalogProfileAndWeb(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("PIPKIN_CONFIG", path)
	t.Setenv("PIPKIN_PROVIDER_PROFILE", "")
	t.Setenv("PIPKIN_PROVIDER", "openai")
	t.Setenv("PIPKIN_BASE_URL", "")
	t.Setenv("PIPKIN_MODEL", "")
	if e := os.WriteFile(path, []byte(`{"custom_field":"keep"}`), 0600); e != nil {
		t.Fatal(e)
	}
	c := modelCatalog{Source: catalogURL, FetchedAt: time.Now()}
	if e := json.Unmarshal([]byte(catalogFixture), &c.Providers); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(c)
	if e := atomicFile(catalogPath(), b, 0600); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	if e := runCatalog([]string{"add-profile", "--provider", "anthropic", "--model", "claude-test", "--name", "claude"}, &out); e != nil {
		t.Fatal(e)
	}
	if e := addPublishedProfile(c, "anthropic", "claude-test", "claude"); e == nil {
		t.Fatal("profile overwritten")
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"custom_field": "keep"`) {
		t.Fatal("lost existing config")
	}
	h := webHandlerForRoot(t.TempDir())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/models?provider=anthropic", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "claude-test") || !strings.Contains(w.Body.String(), "Create profile") {
		t.Fatalf("catalogue web route: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/models", strings.NewReader("action=refresh")))
	if w.Code != 403 {
		t.Fatalf("CSRF: %d", w.Code)
	}
}
func TestCatalogDiscoveryPagination(t *testing.T) {
	t.Setenv("TEST_CATALOG_KEY", "test-secret")
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "test-secret" {
			t.Error("wrong discovery request")
		}
		if calls == 1 {
			fmt.Fprint(w, `{"data":[{"id":"claude-a"}],"has_more":true,"last_id":"a"}`)
		} else {
			if r.URL.Query().Get("after_id") != "a" {
				t.Error("missing cursor")
			}
			fmt.Fprint(w, `{"data":[{"id":"claude-b"}],"has_more":false}`)
		}
	}))
	defer s.Close()
	models, e := discoverModels(context.Background(), Config{Provider: "anthropic", BaseURL: s.URL + "/v1", APIKeyEnv: "TEST_CATALOG_KEY"}, s.Client())
	if e != nil || len(models) != 2 || calls != 2 {
		t.Fatalf("discovery: %v %+v", e, models)
	}
}
