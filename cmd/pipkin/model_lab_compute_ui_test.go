package main

import (
	"strings"
	"testing"
)

func TestComputeGuidedProfileAndConsent(t *testing.T) {
	t.Setenv("PIPKIN_MODEL_LAB_HOME", t.TempDir())
	values := map[string]string{"profile": "cluster", "name": "ticket-v1", "demo-dir": "/tmp/demo", "model": "Qwen/Qwen2.5-0.5B-Instruct", "epochs": "2", "rank": "4", "max-length": "512", "gpus": "2", "storage": "20Gi", "deadline": "7200", "revision": "main"}
	args, err := computeGuidedArgs("compute-train", func(k string) string { return values[k] })
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.HasPrefix(joined, "kube --profile cluster train") || !strings.HasSuffix(joined, "--confirm-submit") || !strings.Contains(joined, "--gpus 2") {
		t.Fatal(args)
	}
	delete(values, "profile")
	if _, err := computeGuidedArgs("compute-train", func(k string) string { return values[k] }); err == nil {
		t.Fatal("missing profile accepted")
	}
	if _, err := labArgs(`["kube","--profile","cluster","train"]`); err == nil {
		t.Fatal("raw remote commands must use guided UI")
	}
}
