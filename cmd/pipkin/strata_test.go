package main

import (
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

func TestStrataProfileRouting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("PIPKIN_CONFIG", path)
	for _, key := range []string{"PIPKIN_PROVIDER_PROFILE", "PIPKIN_PROVIDER", "PIPKIN_BASE_URL", "PIPKIN_MODEL", "PIPKIN_API_KEY_ENV"} {
		t.Setenv(key, "")
	}
	t.Setenv("OPENAI_API_KEY", "never-send")
	if err := os.WriteFile(path, []byte(`{"provider":"openai","provider_profiles":{"large":{"provider":"strata","model":"large-model"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := loadProviderConfig("large")
	if cfg.configError != nil || cfg.BaseURL != "http://127.0.0.1:8080/v1" || cfg.Model != "large-model" || cfg.APIKeyEnv != "" || !cfg.supportsAgentic() || cfg.hostedArchive(true) {
		t.Fatalf("wrong profile: %+v", cfg)
	}
	p := cfg.ProviderProfiles["large"]
	if route, err := consoleProfileRoute(p); err != nil || route.BaseURL != cfg.BaseURL || route.APIKeyEnv != "" {
		t.Fatalf("wrong settings route: %+v %v", route, err)
	}
	stage, err := stageConfig(cfg, AgentProfile{StageProviders: map[string]string{"draft": "large"}}, deliveryStage{Kind: "draft"})
	if err != nil || stage.BaseURL != cfg.BaseURL || stage.Provider != "strata" {
		t.Fatalf("wrong stage: %+v %v", stage, err)
	}
	discovery, err := catalogDiscoveryConfig("strata", "")
	if err != nil || discovery.BaseURL != cfg.BaseURL {
		t.Fatalf("wrong discovery: %+v %v", discovery, err)
	}
	t.Setenv("PIPKIN_PROVIDER", "strata")
	t.Setenv("PIPKIN_MODEL", "large-model")
	if direct := loadConfig(); direct.configError != nil || direct.BaseURL != cfg.BaseURL || direct.Model != cfg.Model || direct.APIKeyEnv != "" {
		t.Fatalf("wrong direct config: %+v", direct)
	}
	t.Setenv("PIPKIN_BASE_URL", "https://api.openai.com/v1")
	if loadConfig().configError == nil {
		t.Fatal("accepted hosted OpenAI URL for Strata")
	}
}

func TestStrataDiscoveryAndCompletion(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "never-send")
	t.Setenv("PIPKIN_STRATA_TEST_KEY", "secret")
	for _, keyEnv := range []string{"", "PIPKIN_STRATA_TEST_KEY"} {
		t.Run(keyEnv, func(t *testing.T) {
			var auth string
			if keyEnv != "" {
				auth = "Bearer secret"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != auth {
					t.Error("incorrect credentials")
				}
				switch r.URL.Path {
				case "/v1/models":
					fmt.Fprint(w, `{"data":[{"id":"strata-large"}]}`)
				case "/v1/chat/completions":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body["model"] != "strata-large" || body["max_tokens"] != float64(512) || body["response_format"] != nil || body["guided_json"] != nil || body["structured_outputs"] != nil {
						t.Errorf("unexpected request %+v", body)
					}
					fmt.Fprint(w, `{"model":"strata-large","choices":[{"message":{"content":"{\"changes\":[]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			cfg := Config{Provider: "strata", BaseURL: server.URL + "/v1", Model: "strata-large", APIKeyEnv: keyEnv, MaxOutputTokens: 512}
			models, err := discoverModels(context.Background(), cfg, server.Client())
			if err != nil || len(models) != 1 || models[0].ID != cfg.Model {
				t.Fatalf("discovery: %+v %v", models, err)
			}
			ctx := context.WithValue(context.Background(), outputSchemaKey{}, editOutputSchema)
			job := &WorkflowJob{}
			answer, err := chatCompletion(ctx, cfg, "edit files", "test", job)
			if err != nil || answer != `{"changes":[]}` || job.InputTokens != 4 || job.OutputTokens != 3 {
				t.Fatalf("completion: %q %v %+v", answer, err, job)
			}
			cfg.APIKeyEnv = "PIPKIN_STRATA_TEST_MISSING"
			t.Setenv(cfg.APIKeyEnv, "")
			if _, err := chatCompletion(ctx, cfg, "", "test", nil); err == nil {
				t.Fatal("missing configured key was accepted")
			}
		})
	}
}

func TestStrataInferenceTimeouts(t *testing.T) {
	cfg := Config{Provider: "strata"}
	if inferenceTimeout(cfg, 2*time.Minute) != strataRequestTimeout || textProviderHTTP(cfg).Timeout != strataRequestTimeout {
		t.Fatal("unexpected Strata request timeout")
	}
	if textProviderHTTP(cfg).CheckRedirect == nil || textProviderHTTP(Config{Provider: "vllm"}) != providerHTTP {
		t.Fatal("existing HTTP protections/defaults not preserved")
	}
	cfg = Config{Provider: "openai", ProviderProfiles: map[string]ProviderProfile{"large": {Provider: "strata"}}}
	if workflowInferenceTimeout(cfg, AgentProfile{StageProviders: map[string]string{"review": "large"}}, time.Minute) != strataWorkflowTimeout {
		t.Fatal("mixed workflows need extended deadline")
	}
	if workflowInferenceTimeout(cfg, AgentProfile{}, time.Minute) != time.Minute {
		t.Fatal("unrouted hosted jobs must retain their deadline")
	}
}

func TestStrataConnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("PIPKIN_CONFIG", path)
	if err := os.WriteFile(path, []byte(`{"custom_setting":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	multiple := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request to Strata")
		}
		if multiple {
			fmt.Fprint(w, `{"data":[{"id":"one"},{"id":"two"}]}`)
		} else {
			fmt.Fprint(w, `{"data":[{"id":"large"}]}`)
		}
	}))
	defer server.Close()
	var out strings.Builder
	args := []string{"connect-strata", "--base-url", server.URL + "/v1", "--name", "large"}
	if err := runCatalog(args, &out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		CustomSetting    bool                       `json:"custom_setting"`
		ProviderProfiles map[string]ProviderProfile `json:"provider_profiles"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if p := saved.ProviderProfiles["large"]; !saved.CustomSetting || p.Provider != "strata" || p.Model != "large" || p.MaxContextBytes != 16000 || p.MaxOutputTokens != 2048 {
		t.Fatalf("unexpected saved settings: %+v", saved)
	}
	if err := runCatalog(args, &out); err == nil {
		t.Fatal("existing profile overwritten")
	}
	multiple = true
	args = []string{"connect-strata", "--base-url", server.URL + "/v1", "--name", "other"}
	if err := runCatalog(args, &out); err == nil {
		t.Fatal("selected an ambiguous model")
	}
	if err := runCatalog(append(args, "--model", "missing"), &out); err == nil {
		t.Fatal("accepted a nonexistent model")
	}
	if err := runCatalog(append(args, "--model", "two"), &out); err != nil {
		t.Fatal(err)
	}
}
