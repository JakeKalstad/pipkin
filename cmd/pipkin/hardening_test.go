package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHardeningStaleDecisions(t *testing.T) {
	_, dir := testReviewJob(t)
	a, _ := loadDecisions(dir)
	b, _ := loadDecisions(dir)
	a.Decisions["main.go"] = decisionApproved
	if e := saveDecisions(dir, a); e != nil {
		t.Fatal(e)
	}
	b.Decisions["main.go"] = decisionRejected
	if e := saveDecisions(dir, b); e == nil {
		t.Fatal("stale save accepted")
	}
	rv, e := workflowReview(dir)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = copyApprovedChanges(dir, reviewableFiles(rv), &b); e == nil {
		t.Fatal("stale apply accepted")
	}
}
func TestHardeningSnapshotLinks(t *testing.T) {
	root, dir := testReviewJob(t)
	outside := filepath.Join(root, "main.go")
	target := filepath.Join(dir, "review", "before", "main.go")
	if e := os.MkdirAll(filepath.Dir(target), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Link(outside, target); e != nil {
		t.Fatal(e)
	}
	if e := writePrivateSnapshot(dir, target, []byte("replacement")); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(outside)
	if string(b) != "old\n" {
		t.Fatal("hard link overwritten")
	}
	if e := os.Remove(target); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(outside, target); e != nil {
		t.Fatal(e)
	}
	if e := writePrivateSnapshot(dir, target, []byte("bad")); e == nil {
		t.Fatal("symlink accepted")
	}
}
func TestHardeningInterruptedApply(t *testing.T) {
	root, dir := testReviewJob(t)
	rv, e := workflowReview(dir)
	if e != nil {
		t.Fatal(e)
	}
	d, _ := loadDecisions(dir)
	d.Decisions["main.go"] = decisionApproved
	if e = os.WriteFile(filepath.Join(dir, "apply-pending.json"), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = copyApprovedChanges(dir, reviewableFiles(rv), &d); e == nil || !strings.Contains(e.Error(), "interrupted apply") {
		t.Fatalf("unexpected %v", e)
	}
	b, _ := os.ReadFile(filepath.Join(root, "main.go"))
	if string(b) != "old\n" {
		t.Fatal("changed workspace")
	}
}
func TestHardeningArchiveFailurePreservesExisting(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "archive.zip")
	if e := os.WriteFile(dest, []byte("previous"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := writeZip(root, []*Node{{rel: "missing.txt"}}, dest); e == nil {
		t.Fatal("expected failure")
	}
	b, _ := os.ReadFile(dest)
	if string(b) != "previous" {
		t.Fatal("previous archive lost")
	}
}

func TestHardeningAppliedDecisionImmutable(t *testing.T) {
	_, dir := testReviewJob(t)
	d, _ := loadDecisions(dir)
	d.Decisions["main.go"] = decisionApproved
	d.Applied["main.go"] = true
	if e := saveDecisions(dir, d); e != nil {
		t.Fatal(e)
	}
	d, _ = loadDecisions(dir)
	d.Decisions["main.go"] = decisionRejected
	if e := saveDecisions(dir, d); e == nil {
		t.Fatal("changed applied decision")
	}
}
