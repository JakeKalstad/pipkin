package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectEnvironmentRequiresTrust(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PIPKIN_ENV_FILE", "")
	t.Setenv("PIPKIN_TRUST_PROJECT_ENV", "0")
	const name = "PIPKIN_TEST_PROJECT_TRUST_REGRESSION"
	old, existed := os.LookupEnv(name)
	t.Cleanup(func() {
		if existed {
			os.Setenv(name, old)
		} else {
			os.Unsetenv(name)
		}
	})
	os.Unsetenv(name)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(cwd); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(project, ".env"), []byte(name+"=untrusted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadEnvironment(); err != nil {
		t.Fatal(err)
	}
	if _, ok := os.LookupEnv(name); ok {
		t.Fatal("untrusted project env was loaded")
	}
	t.Setenv("PIPKIN_TRUST_PROJECT_ENV", "1")
	if err := loadEnvironment(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv(name) != "untrusted" {
		t.Fatal("explicitly trusted project env was not loaded")
	}
}

func TestArchiveProtectsCredentialsAndDeduplicates(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(t.TempDir(), "input.zip")
	names := []string{"main.go", "tls.pem", "server.KEY", "cert.p12", "id_ed25519", ".env.example", ".netrc", ".aws/credentials"}
	var selected []*Node
	for _, name := range names {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		selected = append(selected, &Node{rel: name, includeHidden: true})
	}
	selected = append(selected, &Node{rel: "main.go"})
	if err := writeZip(root, selected, dest); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 2 || zr.File[0].Name != ".env.example" || zr.File[1].Name != "main.go" {
		t.Fatal("unexpected ZIP entries")
	}
	big := filepath.Join(root, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate((8 << 20) + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := writeZip(root, []*Node{{rel: "big.bin"}}, dest); err == nil {
		t.Fatal("oversize archive input accepted")
	}
}

func TestRunWideBudgetCeilings(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, []byte(`{"max_context_bytes":9000,"max_output_tokens":1000}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPKIN_CONFIG", config)
	t.Setenv("PIPKIN_PROVIDER", "openai")
	t.Setenv("PIPKIN_PROVIDER_PROFILE", "")
	t.Setenv("PIPKIN_BASE_URL", "")
	t.Setenv("PIPKIN_MODEL", "")
	t.Setenv("PIPKIN_API_KEY_ENV", "")
	t.Setenv("PIPKIN_MAX_CONTEXT_BYTES", "5000")
	t.Setenv("PIPKIN_MAX_OUTPUT_TOKENS", "2000")
	cfg := loadConfig()
	if cfg.configError != nil || cfg.MaxContextBytes != 5000 || cfg.MaxOutputTokens != 1000 {
		t.Fatalf("wrong limits: %+v", cfg)
	}
	t.Setenv("PIPKIN_MAX_OUTPUT_TOKENS", "bad")
	if loadConfig().configError == nil {
		t.Fatal("invalid budget accepted")
	}
	if err := checkTextBudget(Config{MaxContextBytes: 5}, "abc", []chatMessage{{"user", "def"}}); err == nil {
		t.Fatal("budget exceeded")
	}
}

func TestOfficialOpenAIJSONModeForEditsOnly(t *testing.T) {
	t.Setenv("PIPKIN_TEST_JSON_MODE_KEY", "fixture")
	t.Setenv("PIPKIN_OPENAI_JSON_MODE", "")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	var formats []bool
	http.DefaultTransport = hostedPromptTransport(func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		f, _ := body["response_format"].(map[string]any)
		formats = append(formats, f["type"] == "json_object")
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"hello"}}]}`))}, nil
	})
	cfg := Config{Provider: "openai", BaseURL: "https://api.openai.com/v1", Model: "fixture", APIKeyEnv: "PIPKIN_TEST_JSON_MODE_KEY"}
	edit := context.WithValue(context.Background(), outputSchemaKey{}, editOutputSchema)
	for _, ctx := range []context.Context{edit, context.Background()} {
		if _, err := chatCompletion(ctx, cfg, "Return JSON", "request", nil); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PIPKIN_OPENAI_JSON_MODE", "0")
	if _, err := chatCompletion(edit, cfg, "Return JSON", "request", nil); err != nil {
		t.Fatal(err)
	}
	if len(formats) != 3 || !formats[0] || formats[1] || formats[2] {
		t.Fatalf("wrong response formats: %v", formats)
	}
}

func TestOfficialEndpointsRequireTLSAndValidIDs(t *testing.T) {
	for _, base := range []string{"http://api.anthropic.com/v1", "https://api.anthropic.com/v1/messages", "https://api.anthropic.com:8443/v1"} {
		if validateProviderRouting(Config{Provider: "anthropic", BaseURL: base}) == nil {
			t.Errorf("accepted %s", base)
		}
	}
	for _, id := range []string{"../files", "?secret=x", "..", "a/b", "%2e", ""} {
		if validRemoteID(id) {
			t.Errorf("accepted %s", id)
		}
	}
}

func TestMCPRejectsIntermediateJobSymlink(t *testing.T) {
	out, external := t.TempDir(), t.TempDir()
	t.Setenv("PIPKIN_OUTPUT_DIR", out)
	base := filepath.Join(out, "jobs")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(external, "job-test"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(base, "project")); err != nil {
		t.Fatal(err)
	}
	if _, err := mcpJob(filepath.Join(base, "project", "job-test")); err == nil {
		t.Fatal("intermediate symlink accepted")
	}
}
