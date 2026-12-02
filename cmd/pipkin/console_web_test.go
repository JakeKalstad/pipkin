package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func consoleRequest(h http.Handler, method, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if method == "POST" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func consoleToken(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	w := consoleRequest(h, "GET", path, nil)
	if w.Code != 200 {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
	}
	m := regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`).FindStringSubmatch(w.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing csrf: %s", path)
	}
	return m[1]
}
func setConsoleTestEnv(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	out := t.TempDir()
	path := filepath.Join(out, "config.json")
	t.Setenv("PIPKIN_CONFIG", path)
	t.Setenv("PIPKIN_OUTPUT_DIR", out)
	t.Setenv("PIPKIN_PROVIDER", "openai")
	t.Setenv("PIPKIN_PROVIDER_PROFILE", "")
	t.Setenv("PIPKIN_BASE_URL", "")
	t.Setenv("PIPKIN_MODEL", "")
	t.Setenv("PIPKIN_API_KEY_ENV", "")
	t.Setenv("PIPKIN_AGENT_PROFILE", "")
	t.Setenv("PIPKIN_TRUST_CATALOG_PRICES", "")
	t.Setenv("LANGFUSE_BASE_URL", "")
	return root, path
}
func TestConsoleSettingsAndOverview(t *testing.T) {
	root, path := setConsoleTestEnv(t)
	raw := []byte(`{"keep":{"value":true},"provider_profiles":{"local":{"provider":"vllm","model":"local"}}}`)
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	h := webHandlerForRoot(root)
	for _, route := range []string{"/overview", "/settings", "/experiments", "/models", "/profiles"} {
		w := consoleRequest(h, "GET", route, nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "Budgets &amp; routing") {
			t.Fatalf("route %s %d", route, w.Code)
		}
	}
	token := consoleToken(t, h, "/settings")
	form := url.Values{"csrf": {token}, "revision": {profileRevision(raw)}, "action": {"budget"}, "budget_tokens": {"100000"}, "budget_calls": {"8"}, "budget_usd": {"3.125001"}}
	if w := consoleRequest(h, "POST", "/settings", form); w.Code != 303 {
		t.Fatalf("save %d", w.Code)
	}
	if w := consoleRequest(h, "POST", "/settings", form); w.Code != 422 || !strings.Contains(w.Body.String(), "Settings changed") {
		t.Fatal("stale edit accepted", w.Code)
	}
	data, _ := os.ReadFile(path)
	cfg := loadConfig()
	if cfg.WorkflowBudget.MaxCostMicros != 3125001 || cfg.WorkflowBudget.MaxTokens != 100000 || cfg.WorkflowBudget.MaxCalls != 8 || !strings.Contains(string(data), `"keep"`) {
		t.Fatalf("bad budget save: %+v", cfg.WorkflowBudget)
	}
	form = url.Values{"csrf": {token}, "revision": {profileRevision(data)}, "action": {"routes"}, "agent": {"builtin"}, "route_draft": {"local"}, "route_review": {"local"}}
	if w := consoleRequest(h, "POST", "/settings", form); w.Code != 303 {
		t.Fatalf("route save %d %s", w.Code, w.Body.String())
	}
	data, _ = os.ReadFile(path)
	form = url.Values{"csrf": {token}, "revision": {profileRevision(data)}, "action": {"price"}, "price_key": {"vllm/local"}, "input": {"0"}, "output": {"0"}, "cache_read": {"0"}, "cache_write": {"0"}}
	if w := consoleRequest(h, "POST", "/settings", form); w.Code != 303 {
		t.Fatalf("price save %d", w.Code)
	}
	cfg = loadConfig()
	if cfg.AgentProfiles["builtin"].StageProviders["draft"] != "local" || len(cfg.TokenPrices) != 1 {
		t.Fatal("missing configuration")
	}
	form.Set("csrf", "wrong")
	if w := consoleRequest(h, "POST", "/settings", form); w.Code != 403 {
		t.Fatal("csrf accepted")
	}
	// Create a workspace job plus a foreign job. Only the first contributes to metrics.
	for i, jobRoot := range []string{root, t.TempDir()} {
		dir := filepath.Join(outputDirectory(), "jobs", filepath.Base(root), fmt.Sprintf("job-%d", i))
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
		cost := int64(25)
		job := WorkflowJob{Root: jobRoot, ID: filepath.Base(dir), Status: "completed", Created: "2026-01-01T00:00:00Z", ModelCalls: []ModelCallMetric{{InputTokens: 100, OutputTokens: 10, UsageKnown: true, CostMicros: &cost}}}
		if e := saveJob(dir, job); e != nil {
			t.Fatal(e)
		}
	}
	view := loadConsoleOverview(root, cfg)
	if view.Deliveries != 1 || view.Usage.Input != 100 || view.Usage.KnownCostMicros != 25 {
		t.Fatalf("scope/metrics: %+v", view)
	}
	if w := consoleRequest(h, "GET", "/overview", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "$0.000025") {
		t.Fatal("dashboard rendering", w.Code)
	}
}
func TestWebExperimentPreviewLaunchAndFrozenInput(t *testing.T) {
	root, path := setConsoleTestEnv(t)
	t.Setenv("PIPKIN_WEB_TEST_KEY", "mock-key")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var p struct {
			Model    string
			Messages []chatMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		text, _ := json.Marshal(p.Messages)
		if strings.Contains(string(text), "CHANGED_AFTER_PREVIEW") {
			t.Error("live source leaked into frozen experiment")
		}
		response := `{"changes":[{"path":"a.txt","content":"new"}]}`
		if p.Model == "b" {
			response = `{"changes":[]}`
		}
		fmt.Fprintf(w, `{"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":20}},"choices":[{"message":{"content":%q}}]}`, response)
	}))
	defer server.Close()
	cfg := Config{ProviderProfiles: map[string]ProviderProfile{"a": {Provider: "openai", BaseURL: server.URL, Model: "a", APIKeyEnv: "PIPKIN_WEB_TEST_KEY", MaxOutputTokens: 128}, "b": {Provider: "openai", BaseURL: server.URL, Model: "b", APIKeyEnv: "PIPKIN_WEB_TEST_KEY", MaxOutputTokens: 128}}, TokenPrices: map[string]TokenRates{"openai/a": {Input: 1, Output: 2, CacheRead: .5, CacheWrite: 1}, "openai/b": {Input: 2, Output: 3, CacheRead: .5, CacheWrite: 2}}}
	raw, _ := json.Marshal(cfg)
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	for name, body := range map[string]string{"a.txt": "old", ".env": "PRIVATE"} {
		if e := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	h := webHandlerForRoot(root)
	token := consoleToken(t, h, "/experiments")
	form := url.Values{"csrf": {token}, "action": {"preview"}, "prompt": {"replace a.txt with new"}, "files": {"a.txt"}, "expected_files": {`{"a.txt":"new"}`}, "exact_output": {"1"}, "profile_1": {"a"}, "profile_2": {"b"}, "repetitions": {"1"}, "seed": {"42"}, "workflow_tokens": {"100000"}, "workflow_calls": {"1"}, "workflow_usd": {"1"}, "experiment_tokens": {"200000"}, "experiment_calls": {"2"}, "experiment_usd": {"2"}}
	form.Set("files", ".env")
	if w := consoleRequest(h, "POST", "/experiments", form); w.Code != 422 {
		t.Fatal("secret selected", w.Code)
	}
	form.Set("files", "a.txt")
	w := consoleRequest(h, "POST", "/experiments", form)
	if w.Code != 303 || calls.Load() != 0 {
		t.Fatalf("preview %d calls %d %s", w.Code, calls.Load(), w.Body.String())
	}
	location := w.Header().Get("Location")
	u, _ := url.Parse(location)
	id := u.Query().Get("id")
	if id == "" {
		t.Fatal("missing preview ID")
	}
	w = consoleRequest(h, "GET", location, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Snapshot SHA-256") || !strings.Contains(w.Body.String(), "price") && !strings.Contains(w.Body.String(), "rates") {
		t.Fatal("preview not rendered", w.Code)
	}
	other := webHandlerForRoot(t.TempDir())
	if w := consoleRequest(other, "GET", location, nil); w.Code != 404 {
		t.Fatal("foreign experiment accessible", w.Code)
	}
	launch := url.Values{"csrf": {token}, "action": {"launch"}, "id": {id}}
	if w := consoleRequest(h, "POST", "/experiments", launch); w.Code != 422 || calls.Load() != 0 {
		t.Fatal("unconfirmed launch", w.Code)
	}
	if e := os.WriteFile(filepath.Join(root, "a.txt"), []byte("CHANGED_AFTER_PREVIEW"), 0600); e != nil {
		t.Fatal(e)
	}
	launch.Set("confirm", "1")
	if w := consoleRequest(h, "POST", "/experiments", launch); w.Code != 303 {
		t.Fatalf("launch %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	var rec webExperimentRecord
	var dir string
	for time.Now().Before(deadline) {
		dir, rec, _ = loadExperimentRecord(root, id)
		if rec.Status != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if rec.Status != "completed" || calls.Load() != 2 {
		t.Fatalf("status=%s calls=%d error=%s", rec.Status, calls.Load(), rec.Error)
	}
	var report benchmarkReport
	if e := readConsoleJSON(filepath.Join(dir, "report.json"), &report, experimentRecordLimit); e != nil {
		t.Fatal(e)
	}
	if len(report.Runs) != 2 || report.Arms["arm-1"].QualityPassed != 1 || report.Arms["arm-2"].QualityPassed != 0 || report.Runs[0].InputSHA256 != rec.FixtureSHA {
		t.Fatalf("bad report %+v", report.Arms)
	}
	w = consoleRequest(h, "GET", location, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Arm comparison") || !strings.Contains(w.Body.String(), "Pass") {
		t.Fatalf("results %d %s", w.Code, w.Body.String())
	}
	w = consoleRequest(h, "GET", location+"&download=report", nil)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal("download failed", w.Code)
	}
	if w := consoleRequest(h, "POST", "/experiments", launch); w.Code != 422 || calls.Load() != 2 {
		t.Fatal("duplicate launch", w.Code)
	}
	source, _ := os.ReadFile(filepath.Join(root, "a.txt"))
	if string(source) != "CHANGED_AFTER_PREVIEW" {
		t.Fatal("benchmark applied result to workspace")
	}
}
