package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditReviewArchiveTampering(t *testing.T) {
	_, dir := testReviewJob(t)
	raw, err := os.ReadFile(filepath.Join(dir, "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	var job WorkflowJob
	if err = json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	job.InputSHA256, err = shaFile(filepath.Join(dir, "input.zip"))
	if err != nil {
		t.Fatal(err)
	}
	job.OutputSHA256, err = shaFile(filepath.Join(dir, "result.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if err = saveJob(dir, job); err != nil {
		t.Fatal(err)
	}
	rv, err := workflowReview(dir)
	if err != nil {
		t.Fatal(err)
	}
	zipFixture(t, filepath.Join(dir, "result.zip"), map[string]string{"main.go": "tampered"})
	if _, err = workflowReview(dir); err == nil || !strings.Contains(err.Error(), "integrity") {
		t.Fatal("modified archive accepted", err)
	}
	d := reviewDecisions{Decisions: map[string]string{"main.go": decisionApproved}, Applied: map[string]bool{}}
	if _, err = copyApprovedChanges(dir, reviewableFiles(rv), &d); err == nil || !strings.Contains(err.Error(), "integrity") {
		t.Fatal("modified archive applied", err)
	}
}

func TestAuditReviewCacheNotSourceOfWrites(t *testing.T) {
	root, dir := testReviewJob(t)
	rv, err := workflowReview(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rv.Files {
		if f.Path == "main.go" {
			if err = os.WriteFile(f.After, []byte("tampered cache"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	d := reviewDecisions{Decisions: map[string]string{"main.go": decisionApproved}, Applied: map[string]bool{}}
	if _, err = copyApprovedChanges(dir, reviewableFiles(rv), &d); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, "main.go"))
	if err != nil || string(body) != "new\n" {
		t.Fatal(string(body), err)
	}
}

func TestAuditCanonicalAndProtectedZIPPaths(t *testing.T) {
	for _, p := range []string{"a/../b", "a//b", ".git/config", ".env", "nested/.env.production", "a\nfile"} {
		if safeArchivePath(p, false) {
			t.Fatalf("accepted %q", p)
		}
	}
	if !safeArchivePath(".github/workflows/ci.yml", false) || !safeArchivePath("src/", true) {
		t.Fatal("valid archive path rejected")
	}
}

func TestAuditWebReviewWorkspaceIsolation(t *testing.T) {
	_, source := testReviewJob(t)
	base := t.TempDir()
	t.Setenv("PIPKIN_OUTPUT_DIR", base)
	dir := filepath.Join(base, "jobs", "other", "job-test")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"job.json", "input.zip", "result.zip"} {
		if err := copyFile(filepath.Join(source, name), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	h := webHandlerForRoot(t.TempDir())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/review?job=other/job-test", nil))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "does not belong") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestAuditRendezvousCleanupVisible(t *testing.T) {
	for _, g := range labGroupsFor(computeActions()) {
		if g.ID == "compute" {
			for _, a := range g.Tasks {
				if a.Name == "compute-clean-rendezvous" {
					return
				}
			}
		}
	}
	t.Fatal("cleanup not reachable")
}
