package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalOutputSchema(t *testing.T) {
	ctx := context.WithValue(context.Background(), outputSchemaKey{}, editOutputSchema)
	for _, tc := range []struct {
		mode, provider, field string
		fail                  bool
	}{
		{"", "vllm", "response_format", false}, {"structured", "vllm", "structured_outputs", false}, {"guided_json", "vllm", "guided_json", false},
		{"off", "vllm", "", false}, {"bad", "vllm", "", true}, {"", "openai", "", false},
	} {
		t.Setenv("PIPKIN_VLLM_SCHEMA_MODE", tc.mode)
		p := map[string]any{}
		err := applyLocalOutputSchema(ctx, Config{Provider: tc.provider}, p)
		if (err != nil) != tc.fail {
			t.Fatalf("mode %q: %v", tc.mode, err)
		}
		if tc.field == "" && len(p) != 0 {
			t.Fatalf("unexpected payload: %v", p)
		}
		if tc.field != "" && p[tc.field] == nil {
			t.Fatalf("missing %s", tc.field)
		}
		if _, err := json.Marshal(p); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PIPKIN_VLLM_SCHEMA_MODE", "")
	p := map[string]any{}
	if err := applyLocalOutputSchema(context.Background(), Config{Provider: "vllm"}, p); err != nil || len(p) != 0 {
		t.Fatal("free prompt affected", err)
	}
}

func TestModelLabGuided(t *testing.T) {
	values := map[string]string{"name": "tickets-v1", "schema": "schema.json"}
	args, err := guidedLabArgs("contract", func(k string) string { return values[k] })
	if err != nil || strings.Join(args, " ") != "contract --name tickets-v1 --schema schema.json" {
		t.Fatal(args, err)
	}
	if _, err = guidedLabArgs("train", func(string) string { return "" }); err == nil {
		t.Fatal("missing fields accepted")
	}
	if _, err = labArgs(`["sh","-c","id"]`); err == nil {
		t.Fatal("unsupported command accepted")
	}
	t.Setenv("PIPKIN_MODEL_LAB_WEB", "0")
	h := webHandlerForRoot(t.TempDir())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/model-lab", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Execution disabled") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/model-lab", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	t.Setenv("PIPKIN_MODEL_LAB_WEB", "1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/model-lab", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Dependency health") || !strings.Contains(w.Body.String(), "Check Python dependencies and CUDA") || !strings.Contains(w.Body.String(), "Train adapter") || !strings.Contains(w.Body.String(), "Benchmark and promote automatically") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/model-lab", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestExportReviewedExample(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		f, e := os.Create(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		z := zip.NewWriter(f)
		w, e := z.Create("main.go")
		if e != nil {
			t.Fatal(e)
		}
		_, _ = w.Write([]byte(content))
		if e = z.Close(); e != nil {
			t.Fatal(e)
		}
		_ = f.Close()
	}
	write("input.zip", "package main\n")
	write("result.zip", "package main\n// updated\n")
	input, _ := shaFile(filepath.Join(dir, "input.zip"))
	output, _ := shaFile(filepath.Join(dir, "result.zip"))
	if e := saveJob(dir, WorkflowJob{Status: "completed", InputSHA256: input, OutputSHA256: output}); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "prompt.txt"), []byte("add a comment"), 0600); e != nil {
		t.Fatal(e)
	}
	target := filepath.Join(dir, "training.jsonl")
	if e := exportReviewedExample(dir, target); e == nil {
		t.Fatal("unreviewed accepted")
	}
	if e := saveDecisions(dir, reviewDecisions{Decisions: map[string]string{"main.go": decisionApproved}, Applied: map[string]bool{"main.go": true}}); e != nil {
		t.Fatal(e)
	}
	if e := exportReviewedExample(dir, target); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(target)
	if e != nil {
		t.Fatal(e)
	}
	var row struct {
		Prompt string
		Output Changes
	}
	if e = json.Unmarshal(b, &row); e != nil || len(row.Output.Changes) != 1 || !strings.Contains(row.Prompt, "add a comment") {
		t.Fatal(string(b), e)
	}
	if e = exportReviewedExample(dir, target); e == nil {
		t.Fatal("overwrote dataset")
	}
	write("result.zip", "tampered")
	if e = exportReviewedExample(dir, filepath.Join(dir, "other.jsonl")); e == nil {
		t.Fatal("accepted tampered archive")
	}
}

func TestActiveEditRouting(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PIPKIN_MODEL_LAB_HOME", root)
	t.Setenv("PIPKIN_MODEL_LAB_USE_ACTIVE_EDITS", "1")
	cfg := Config{Provider: "vllm", Model: "base"}
	if _, err := activeEditModel(cfg); err == nil {
		t.Fatal("missing pointer accepted")
	}
	dir := filepath.Join(root, "active")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key := "84bfdf016aa09d3cbb2eeb853599145e190c4290f135a63936f7bee01574facb"
	b, _ := json.Marshal(map[string]any{"model": "edits-v1", "candidate": map[string]string{"model": "edits-v1", "contract_sha256": key}})
	if err := os.WriteFile(filepath.Join(dir, key), b, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := activeEditModel(cfg)
	if err != nil || got.Model != "edits-v1" {
		t.Fatal(got, err)
	}
	cfg.Provider = "openai"
	got, err = activeEditModel(cfg)
	if err != nil || got.Model != "base" {
		t.Fatal(got, err)
	}
}
