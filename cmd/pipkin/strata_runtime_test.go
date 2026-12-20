package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestStrataRuntimePlanAndControls(t *testing.T) {
	var got []string
	var key string
	run := func(_ context.Context, args []string, keyEnv string, _, _ io.Writer) error {
		got, key = slices.Clone(args), keyEnv
		return nil
	}
	call := func(args ...string) error {
		return strataRuntime(context.Background(), args, io.Discard, io.Discard, run)
	}
	t.Setenv("LOCAL_STRATA_TEST_KEY", "not-in-command-line")
	if err := call("plan", "--family", "qwen", "--model", "q2_0", "--key-env", "LOCAL_STRATA_TEST_KEY", "--context", "16384"); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"launch", "--plan", "--no-tui", "--yes", "--access", "local", "--model=q2_0", "--family=qwen", "16384", "--api-key-env", "LOCAL_STRATA_TEST_KEY"} {
		if !slices.Contains(got, v) {
			t.Fatalf("missing %q: %v", v, got)
		}
	}
	if key != "LOCAL_STRATA_TEST_KEY" || slices.Contains(got, "not-in-command-line") || slices.Contains(got, "--save-preset") {
		t.Fatalf("unexpected plan %v", got)
	}
	for _, tc := range []struct{ args, want []string }{
		{[]string{"doctor"}, []string{"doctor", "--output", "json"}},
		{[]string{"models"}, []string{"models", "list", "--installed", "--output", "json"}},
		{[]string{"downloads"}, []string{"downloads", "list", "--output", "json"}},
		{[]string{"status", "--name", "large"}, []string{"launch", "--status", "--preset", "pipkin-large", "--output", "json"}},
		{[]string{"stop", "--name", "large", "--confirm"}, []string{"launch", "--stop", "--preset", "pipkin-large", "--output", "json"}},
		{[]string{"scan", "--path", "/tmp/model", "--verify-sha"}, []string{"scan", "/tmp/model", "--verify", "sha", "--output", "json"}},
		{[]string{"monitor", "--port", "8085", "--key-env", "LOCAL_STRATA_TEST_KEY"}, []string{"monitor", "--url", "http://127.0.0.1:8085", "--once", "--json", "--credential-env", "LOCAL_STRATA_TEST_KEY"}},
	} {
		if err := call(tc.args...); err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("%v: got %v, err %v", tc.args, got, err)
		}
	}
	for _, args := range [][]string{
		{"start", "--model", "q2_0"}, {"plan"}, {"plan", "--model", "q2_0", "--preset", "other"},
		{"plan", "--model", "q2_0", "--port", "80"}, {"plan", "--model-path", "relative"},
		{"plan", "--model", "q2_0", "--key-env", "MISSING_STRATA_TEST_KEY"},
		{"stop"}, {"stop", "--name", "../bad", "--confirm"}, {"scan", "--path", "relative"},
		{"start", "--model", "q2_0", "--restart", "--confirm-download"}, {"start", "--model", "q2_0", "--access", "lan", "--confirm-download"},
	} {
		got = nil
		if err := call(args...); err == nil || got != nil {
			t.Fatalf("unexpected acceptance of %v: %v", args, got)
		}
	}
}

func TestStrataRuntimeStartConnect(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("PIPKIN_CONFIG", config)
	t.Setenv("LOCAL_STRATA_TEST_KEY", "secret")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected request: %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"data":[{"id":"qwen-local"}]}`)
	}))
	defer srv.Close()
	port := strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	var calls int
	run := func(_ context.Context, args []string, key string, _, _ io.Writer) error {
		if slices.Contains(args, "--plan") {
			return nil
		}
		calls++
		if key != "LOCAL_STRATA_TEST_KEY" || slices.Contains(args, "--restart") || slices.Contains(args, "--plan") || !slices.Contains(args, "pipkin-large") || !slices.Contains(args, "local") {
			t.Fatalf("wrong launch flags: %v", args)
		}
		return nil
	}
	args := []string{"start", "--name", "large", "--model", "q2_0", "--confirm-download", "--port", port, "--key-env", "LOCAL_STRATA_TEST_KEY"}
	var output bytes.Buffer
	for i := 0; i < 2; i++ {
		if err := strataRuntime(context.Background(), args, &output, io.Discard, run); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || !strings.Contains(output.String(), "Verified existing Strata profile") {
		t.Fatal(output.String())
	}
	p, err := existingStrataProfile("large", srv.URL+"/v1", "LOCAL_STRATA_TEST_KEY", "qwen-local")
	if err != nil || p == nil || p.Model != "qwen-local" {
		t.Fatalf("profile: %+v %v", p, err)
	}
	raw, _ := os.ReadFile(config)
	if strings.Contains(string(raw), "secret") {
		t.Fatal("secret stored")
	}
	if err := strataRuntime(context.Background(), append(args, "--api-model", "different"), io.Discard, io.Discard, run); err == nil || calls != 2 {
		t.Fatal("incompatible saved route did not stop launch")
	}
}

func TestStrataStartPreflightFailure(t *testing.T) {
	calls := 0
	run := func(_ context.Context, args []string, _ string, _, _ io.Writer) error {
		calls++
		if !slices.Contains(args, "--plan") {
			t.Fatal("launch after failed plan")
		}
		return fmt.Errorf("insufficient disk")
	}
	err := strataRuntime(context.Background(), []string{"start", "--model", "q2_0", "--confirm-download", "--no-connect"}, io.Discard, io.Discard, run)
	if err == nil || calls != 1 {
		t.Fatalf("unexpected result: %v calls=%d", err, calls)
	}
}

func TestStrataRuntimeEnvironmentAndInstaller(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "not-for-strata")
	t.Setenv("ANTHROPIC_API_KEY", "not-for-strata")
	t.Setenv("STRATA_API_KEY", "not-selected")
	t.Setenv("STRATA_TELEMETRY_KEY", "chosen")
	t.Setenv("HF_TOKEN", "hub-key")
	env := strings.Join(strataEnvironment("STRATA_TELEMETRY_KEY"), "\n")
	if strings.Contains(env, "not-for-strata") || strings.Contains(env, "not-selected") || !strings.Contains(env, "STRATA_TELEMETRY_KEY=chosen") || !strings.Contains(env, "HF_TOKEN=hub-key") {
		t.Fatal("unexpected environment filtering")
	}
	t.Setenv("PIPKIN_STRATA_BIN", "relative")
	if _, err := strataExecutable(); err == nil {
		t.Fatal("relative executable accepted")
	}

	script := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(script, []byte("echo test"), 0600); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("wrong script")))
	err := strataRuntime(context.Background(), []string{"install", "--script", script, "--sha256", hash, "--confirm"}, io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "SHA-256 does not match") {
		t.Fatalf("expected checksum rejection: %v", err)
	}
}

func TestStrataModelLabDiagnostics(t *testing.T) {
	t.Setenv("TEST_STRATA_TELEMETRY_KEY", "secret")
	form := map[string]string{"port": "8081", "key-env": "TEST_STRATA_TELEMETRY_KEY"}
	values := func(n string) string { return form[n] }
	args, err := guidedLabArgs("strata-monitor", values)
	if err != nil || !slices.Equal(args, []string{"strata", "monitor", "--port", "8081", "--key-env", "TEST_STRATA_TELEMETRY_KEY"}) {
		t.Fatalf("diagnostic args: %v %v", args, err)
	}
	if _, err := guidedLabArgs("strata-start", values); err == nil {
		t.Fatal("web launch was accepted")
	}
	if _, err := labArgs(`["strata","start","--confirm-download"]`); err == nil {
		t.Fatal("raw model lab launch was accepted")
	}
	form["port"] = "https://elsewhere"
	if _, err := guidedLabArgs("strata-monitor", values); err == nil {
		t.Fatal("invalid port accepted")
	}
}

func TestStrataExecutableSmoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "strata")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\nif [ -n \"$OPENAI_API_KEY\" ]; then exit 23; fi\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIPKIN_STRATA_BIN", path)
	t.Setenv("OPENAI_API_KEY", "never-send")
	var out bytes.Buffer
	if err := strataRuntime(context.Background(), []string{"doctor"}, &out, &out, executeStrata); err != nil {
		t.Fatal(err)
	}
	if out.String() != "doctor\n--output\njson\n" {
		t.Fatalf("unexpected executable args: %q", out.String())
	}
}
