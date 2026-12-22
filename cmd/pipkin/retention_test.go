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
	"testing"
)

func TestRetentionEndpoint(t *testing.T) {
	for _, endpoint := range []string{"http://127.0.0.1:8000/v1", "https://10.203.1.2:8443/v1", "http://[fd00::1]:8000/v1"} {
		if _, err := retentionEndpoint(endpoint); err != nil {
			t.Fatal(err)
		}
	}
	for _, endpoint := range []string{"https://api.openai.com/v1", "http://localhost:8000/v1", "http://8.8.8.8/v1", "http://0.0.0.0/v1", "http://10.0.0.1/v1?x=y", "http://user@10.0.0.1/v1", "http://10.0.0.1/v1/", "http://10.0.0.1/%76%31", "http://169.254.169.254/v1"} {
		if _, err := retentionEndpoint(endpoint); err == nil {
			t.Fatalf("accepted %s", endpoint)
		}
	}
}

func TestRetentionApplicationPolicy(t *testing.T) {
	calls := 0
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"volatile reply"}}]}`)
	}))
	defer remote.Close()
	u, err := retentionEndpoint(remote.URL + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	oldClient, oldSession, oldEndpoint := providerHTTP, zdrSession, zdrEndpoint
	t.Cleanup(func() { providerHTTP = oldClient; zdrSession = oldSession; zdrEndpoint = oldEndpoint })
	// This exercises application policy only, not kernel confinement.
	session := t.TempDir()
	activateRetention(session, u)
	t.Setenv("PIPKIN_CONFIG", filepath.Join(session, "config.json"))
	t.Setenv("PIPKIN_OUTPUT_DIR", filepath.Join(session, "outputs"))
	t.Setenv("PIPKIN_PROVIDER", "vllm")
	t.Setenv("PIPKIN_PROVIDER_PROFILE", "")
	t.Setenv("PIPKIN_MODEL", "fixture")
	t.Setenv("PIPKIN_BASE_URL", u.String())
	t.Setenv("PIPKIN_API_KEY_ENV", "")
	t.Setenv("LANGFUSE_BASE_URL", remote.URL)
	t.Setenv("LANGFUSE_PUBLIC_KEY", "do-not-send")
	t.Setenv("LANGFUSE_SECRET_KEY", "do-not-send")
	t.Setenv("PIPKIN_LANGFUSE_CAPTURE_IO", "1")
	cfg := loadConfig()
	if cfg.configError != nil {
		t.Fatal(cfg.configError)
	}
	if langfuseURL(cfg) != "" || captureTraceIO(cfg) || reportLangfuse(cfg, WorkflowJob{}) != nil {
		t.Fatal("trace not disabled")
	}
	bad := cfg
	bad.Provider = "openai"
	if validateProviderRouting(bad) == nil {
		t.Fatal("hosted transport accepted")
	}
	bad = cfg
	bad.BaseURL = "http://10.0.0.1/v1"
	if validateProviderRouting(bad) == nil {
		t.Fatal("other private endpoint accepted")
	}
	bad = cfg
	bad.FreePromptTools = []string{"web_search"}
	if validateProviderRouting(bad) == nil {
		t.Fatal("hosted tools accepted")
	}
	for _, path := range []string{"/v1/files", "/v1/chat/completions?foo=bar", "/v1/models/other"} {
		if resp, e := providerHTTP.Get(remote.URL + path); e == nil {
			resp.Body.Close()
			t.Fatalf("unexpected route accepted %s", path)
		}
	}
	if providerHTTP.Transport.(zdrTransport).next.(*http.Transport).Proxy != nil {
		t.Fatal("proxy enabled")
	}
	if cfg.resolveProjectRunner(AgentProfile{Runner: "langgraph"}).Runner != "builtin" {
		t.Fatal("external runner enabled")
	}
	root := t.TempDir()
	h := localWebHost("127.0.0.1:8787", webHandlerForRoot(root))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8787/prompt", nil))
	token := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
	if w.Code != 200 || len(token) != 2 || !strings.Contains(w.Body.String(), "Zero data retention") || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("ZDR web rendering failed: %d", w.Code)
	}
	form := url.Values{"csrf": {token[1]}, "prompt": {"sensitive fixture"}}
	req := httptest.NewRequest("POST", "http://127.0.0.1:8787/prompt", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:8787")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var payload map[string]string
	if err = json.Unmarshal(w.Body.Bytes(), &payload); err != nil || w.Code != 200 || payload["reply"] != "volatile reply" {
		t.Fatalf("unexpected response %d %s", w.Code, w.Body.String())
	}
	dir, err := conversationDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := readConversation(dir, payload["conversation"])
	if err != nil || len(thread.Messages) != 2 || !strings.HasPrefix(dir, session+string(filepath.Separator)) {
		t.Fatal("conversation not session-scoped", err)
	}
	for _, path := range []string{"/copy", "/settings", "/models", "/experiments", "/model-lab", "/workbook", "/instructions/edit", "/mkdocs", "/git"} {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "http://127.0.0.1:8787"+path, nil))
		if w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	for _, path := range []string{"/", "/overview", "/retention"} {
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8787"+path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	for _, tool := range mcpTools() {
		if !zdrMCPAllowed(tool["name"].(string)) {
			t.Fatal("unsafe tool advertised")
		}
	}
	if _, err = mcpCallTool(mcpCall{Name: "pipkin_apply"}); err == nil {
		t.Fatal("apply allowed")
	}
	if err = ensureProject(root); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("workspace mutated", err)
	}
	if calls != 1 {
		t.Fatalf("unexpected outbound calls: %d", calls)
	}
}

func TestRetentionTransportRejectsRedirect(t *testing.T) {
	targetCalls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls++ }))
	defer target.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
	}))
	defer src.Close()
	u, _ := retentionEndpoint(src.URL + "/v1")
	oldClient, oldSession, oldEndpoint := providerHTTP, zdrSession, zdrEndpoint
	defer func() { providerHTTP = oldClient; zdrSession = oldSession; zdrEndpoint = oldEndpoint }()
	activateRetention(t.TempDir(), u)
	if resp, err := providerHTTP.Post(src.URL+"/v1/chat/completions", "application/json", strings.NewReader("secret")); err == nil {
		resp.Body.Close()
		t.Fatal("redirect accepted")
	}
	if targetCalls != 0 {
		t.Fatal("request forwarded")
	}
}
