package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLabInterpreterDiscovery(t *testing.T) {
	t.Setenv("PIPKIN_TRAIN_PYTHON", "")
	t.Setenv("PIPKIN_MODEL_LAB_PYTHON", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	config := t.TempDir()
	t.Setenv("PIPKIN_CONFIG", filepath.Join(config, "config.json"))
	makeEnv := func(name string) string {
		root := filepath.Join(config, name)
		p := filepath.Join(root, "bin", "python")
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "pyvenv.cfg"), []byte("include-system-site-packages = false\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	core := makeEnv("model-lab-core-venv")
	train := makeEnv("model-lab-venv")
	for _, tc := range []struct {
		training bool
		want     string
	}{{false, core}, {true, train}} {
		p, _, err := labPython(tc.training)
		if err != nil || p != tc.want {
			t.Fatalf("want %s, got %s: %v", tc.want, p, err)
		}
	}
	t.Setenv("PIPKIN_TRAIN_PYTHON", train)
	p, source, err := labPython(false)
	if err != nil || p != train || source != "PIPKIN_TRAIN_PYTHON" {
		t.Fatal(p, source, err)
	}
	t.Setenv("PIPKIN_MODEL_LAB_PYTHON", core)
	p, _, err = labPython(false)
	if err != nil || p != core {
		t.Fatal(p, err)
	}
	t.Setenv("PIPKIN_MODEL_LAB_PYTHON", filepath.Join(config, "missing"))
	if _, _, err = labPython(false); err == nil {
		t.Fatal("invalid explicit override silently ignored")
	}
}

func TestLabMissingDependenciesAndDoctor(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python unavailable")
	}
	dir := t.TempDir()
	cmd := exec.Command(python, "-I", "-m", "venv", "--without-pip", dir)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("venv unavailable: %v %s", err, b)
	}
	p := filepath.Join(dir, "bin", "python")
	t.Setenv("PIPKIN_MODEL_LAB_PYTHON", p)
	t.Setenv("PIPKIN_TRAIN_PYTHON", p)
	h := probeLab(context.Background(), false, false, true, true)
	if h.Ready() || !strings.HasPrefix(h.Packages["jsonschema"], "ERROR:") {
		t.Fatalf("unexpected probe: %+v", h)
	}
	if _, err := checkedLabCommand(context.Background(), []string{"infer"}); err == nil || !strings.Contains(err.Error(), "make install-model-lab-core") {
		t.Fatal(err)
	}
	if _, err := checkedLabCommand(context.Background(), []string{"list"}); err != nil {
		t.Fatal("dependency-free command blocked", err)
	}
	var buf bytes.Buffer
	if err := labDoctor(context.Background(), nil, &buf); err == nil {
		t.Fatal("missing core should fail doctor")
	}
	var report map[string]any
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil || report["core_ready"] != false || report["training_ready"] != false {
		t.Fatal(report, err)
	}
	// Ensure a venv intentionally configured to inherit system packages is flagged.
	cfg := filepath.Join(dir, "pyvenv.cfg")
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.ReplaceAll(b, []byte("include-system-site-packages = false"), []byte("include-system-site-packages = true"))
	if err = os.WriteFile(cfg, b, 0600); err != nil {
		t.Fatal(err)
	}
	h = probeLab(context.Background(), false, false, false, false)
	if h.Ready() || !strings.Contains(h.Error, "inherits system site packages") {
		t.Fatalf("contamination not detected: %+v", h)
	}
}
