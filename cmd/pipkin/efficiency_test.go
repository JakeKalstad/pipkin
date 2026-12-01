package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func deltaFixture(t *testing.T, path string, files map[string]string, deleted []string) []byte {
	t.Helper()
	if deleted == nil {
		deleted = []string{}
	}
	manifest, _ := json.Marshal(archiveDeltaManifest{Version: 1, Delete: deleted})
	entries := map[string]string{deltaManifestName: string(manifest)}
	for name, content := range files {
		entries[deltaPrefix+name] = content
	}
	zipFixture(t, path, entries)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSparseArchive337Files(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.zip")
	result := filepath.Join(dir, "result.zip")
	rng := rand.New(rand.NewSource(42))
	originals := map[string]string{"main.go": "original", "remove.go": "remove me"}
	for i := 0; i < 335; i++ {
		b := make([]byte, 4096)
		_, _ = rng.Read(b)
		originals[fmt.Sprintf("assets/%03d.bin", i)] = string(b)
	}
	zipFixture(t, input, originals)
	draftWire := deltaFixture(t, filepath.Join(dir, "draft-wire.zip"), map[string]string{"main.go": "draft", "new.go": "new"}, []string{"remove.go"})
	reviewWire := deltaFixture(t, filepath.Join(dir, "review-wire.zip"), map[string]string{"main.go": "reviewed", "remove.go": "restored"}, []string{"new.go"})
	var projectUploads, reviewUploads, passes int
	var reviewBytes int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/files":
			f, h, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				http.Error(w, "invalid upload", 400)
				return
			}
			defer f.Close()
			data, err := io.ReadAll(f)
			if err != nil {
				t.Error(err)
				return
			}
			if r.ContentLength <= int64(len(data)) {
				t.Error("missing multipart content length")
			}
			if h.Filename == "project.zip" {
				projectUploads++
				if int64(len(data)) != archiveSize(input) {
					t.Error("original ZIP changed")
				}
			} else if h.Filename == "draft.zip" {
				reviewUploads++
				reviewBytes = int64(len(data))
				z, err := zip.NewReader(strings.NewReader(string(data)), int64(len(data)))
				if err != nil {
					t.Error(err)
					return
				}
				if len(z.File) != 3 {
					t.Errorf("review upload contains %d entries, expected manifest + 2 changed files", len(z.File))
				}
				for _, entry := range z.File {
					if strings.Contains(entry.Name, "assets/") {
						t.Errorf("unchanged asset resent: %s", entry.Name)
					}
				}
			} else {
				t.Errorf("unexpected upload: %s", h.Filename)
			}
			fmt.Fprintf(w, `{"id":%q}`, h.Filename)
		case r.Method == "POST" && r.URL.Path == "/responses":
			passes++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["store"] != false || body["max_output_tokens"] != float64(4000) || body["previous_response_id"] != nil {
				t.Errorf("request options: %+v", body)
			}
			instructions, _ := body["instructions"].(string)
			if !strings.Contains(instructions, "pipkin-delta.zip") || !strings.Contains(instructions, "do not extract complete trees") {
				t.Error("missing sparse protocol")
			}
			if passes == 2 && !strings.Contains(instructions, "INCREMENTAL") {
				t.Error("review delta not incremental")
			}
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":20,\"input_tokens_details\":{\"cached_tokens\":30}},\"output\":[{\"type\":\"code_interpreter_call\",\"container_id\":\"pass-%d\"}]}}\n\n", passes)
		case strings.HasSuffix(r.URL.Path, "/files") && strings.HasPrefix(r.URL.Path, "/containers/"):
			if r.URL.Query().Get("after") == "" {
				fmt.Fprint(w, `{"data":[{"id":"first","path":"/mnt/data/project.zip","source":"user"}],"has_more":true,"last_id":"first"}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":"result","path":"/mnt/data/pipkin-delta.zip","source":"assistant"}],"has_more":false}`)
			}
		case strings.HasSuffix(r.URL.Path, "/files/result/content"):
			if strings.Contains(r.URL.Path, "pass-1") {
				_, _ = w.Write(draftWire)
			} else {
				_, _ = w.Write(reviewWire)
			}
		case r.Method == "DELETE":
			fmt.Fprint(w, `{"deleted":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("PIPKIN_TEST_KEY", "fixture")
	cfg := Config{Provider: "openai-archive", BaseURL: server.URL, APIKeyEnv: "PIPKIN_TEST_KEY", Model: "mock", MaxOutputTokens: 4000, MaxContextBytes: 160000}
	job := WorkflowJob{AgentProfile: "builtin"}
	ctx := withWorkflowEvents(context.Background(), func(workflowEvent) {})
	if err := runAgenticDelivery(ctx, cfg, dir, input, result, "Modify main", AgentProfile{Runner: "builtin", ReviewPasses: 1}, &job); err != nil {
		t.Fatal(err)
	}
	if projectUploads != 1 || reviewUploads != 1 || passes != 2 {
		t.Fatalf("uploads=%d/%d passes=%d", projectUploads, reviewUploads, passes)
	}
	actual, err := readArchive(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(actual) != 337 || string(actual["main.go"]) != "reviewed" || string(actual["remove.go"]) != "restored" || actual["new.go"] != nil {
		t.Fatal("incorrect final overlay")
	}
	for name, content := range originals {
		if strings.HasPrefix(name, "assets/") && string(actual[name]) != content {
			t.Fatalf("unchanged member corrupted: %s", name)
		}
	}
	if len(job.ArchivePasses) != 2 || job.ArchivePasses[1].CandidateChanges != 3 || job.ArchivePasses[1].UploadedBytes != reviewBytes || job.InputTokens != 200 || job.CachedTokens != 60 {
		t.Fatalf("incorrect telemetry: %+v", job)
	}
	if reviewBytes >= archiveSize(input)/20 {
		t.Fatalf("sparse candidate unexpectedly large: %d", reviewBytes)
	}
	t.Logf("337-file original: %d bytes; cumulative review upload: %d bytes; draft response: %d bytes; review response: %d bytes", archiveSize(input), reviewBytes, len(draftWire), len(reviewWire))
}

func TestSparseArchiveRejectsAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries map[string]string
	}{
		{"missing manifest", map[string]string{"files/a.txt": "x"}},
		{"unknown version", map[string]string{deltaManifestName: `{"version":2,"delete":[]}`}},
		{"missing delete", map[string]string{deltaManifestName: `{"version":1}`}},
		{"unknown deletion", map[string]string{deltaManifestName: `{"version":1,"delete":["unknown.txt"]}`}},
		{"duplicate deletion", map[string]string{deltaManifestName: `{"version":1,"delete":["a.txt","a.txt"]}`}},
		{"delete and write", map[string]string{deltaManifestName: `{"version":1,"delete":["a.txt"]}`, "files/a.txt": "x"}},
		{"protected path", map[string]string{deltaManifestName: `{"version":1,"delete":[]}`, "files/.env": "x"}},
		{"traversal", map[string]string{deltaManifestName: `{"version":1,"delete":[]}`, "files/../a.txt": "x"}},
		{"collision", map[string]string{deltaManifestName: `{"version":1,"delete":[]}`, "files/a.txt/child": "x"}},
		{"unexpected entry", map[string]string{deltaManifestName: `{"version":1,"delete":[]}`, "README.md": "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			base := filepath.Join(dir, "base.zip")
			wire := filepath.Join(dir, "wire.zip")
			out := filepath.Join(dir, "out.zip")
			zipFixture(t, base, map[string]string{"a.txt": "original", "b.txt": "unchanged"})
			zipFixture(t, wire, tc.entries)
			if _, err := mergeArchiveResult(base, wire, out, true); err == nil {
				t.Fatal("accepted invalid delta")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatal("invalid delta published an output")
			}
		})
	}
}

func TestSparseNoOpAndLegacyOmissions(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.zip")
	wire := filepath.Join(dir, "wire.zip")
	out := filepath.Join(dir, "out.zip")
	zipFixture(t, base, map[string]string{"a.txt": "a", "b.txt": "b"})
	deltaFixture(t, wire, nil, nil)
	if count, err := mergeArchiveResult(base, wire, out, true); err != nil || count != 0 {
		t.Fatalf("no-op delta: %d %v", count, err)
	}
	b, _ := zipChecksums(base)
	o, _ := zipChecksums(out)
	if b["a.txt"] != o["a.txt"] || b["b.txt"] != o["b.txt"] {
		t.Fatal("no-op changed data")
	}
	os.Remove(wire)
	os.Remove(out)
	zipFixture(t, wire, map[string]string{"a.txt": "new"})
	if count, err := mergeArchiveResult(base, wire, out, false); err != nil || count != 1 {
		t.Fatalf("legacy overlay: %d %v", count, err)
	}
	files, err := readArchive(out)
	if err != nil || string(files["b.txt"]) != "b" || string(files["a.txt"]) != "new" {
		t.Fatal("legacy omission caused deletion")
	}
}

func TestFailedReviewCandidateRecovery(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	t.Setenv("PIPKIN_OUTPUT_DIR", dir)
	t.Setenv("PIPKIN_AGENT_PROFILE", "builtin")
	t.Setenv("PIPKIN_TEST_KEY", "fixture")
	t.Setenv("LANGFUSE_BASE_URL", "")
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	wire := deltaFixture(t, filepath.Join(dir, "wire.zip"), map[string]string{"a.txt": "draft"}, nil)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/files":
			fmt.Fprint(w, `{"id":"file"}`)
		case r.Method == "POST" && r.URL.Path == "/responses":
			calls++
			if calls == 1 {
				fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"code_interpreter_call\",\"container_id\":\"draft\"}]}}\n\n")
			} else {
				fmt.Fprint(w, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"Container has too many files. Expected at most 1000 files, but got 1079.\"},\"usage\":{\"input_tokens\":70,\"output_tokens\":5}}}\n\n")
			}
		case r.URL.Path == "/containers/draft/files":
			fmt.Fprint(w, `{"data":[{"id":"result","path":"/mnt/data/pipkin-delta.zip","source":"assistant"}]}`)
		case r.URL.Path == "/containers/draft/files/result/content":
			_, _ = w.Write(wire)
		case r.Method == "DELETE":
			fmt.Fprint(w, `{"deleted":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := Config{Provider: "openai-archive", BaseURL: server.URL, APIKeyEnv: "PIPKIN_TEST_KEY", Model: "mock", MaxContextBytes: 160000}
	var jobDir string
	ctx := withWorkflowEvents(context.Background(), func(e workflowEvent) {
		if e.Type == "job" {
			jobDir = e.Job
		}
	})
	err := workflowSendConfigured(ctx, root, []*Node{{rel: "a.txt"}}, "Edit", true, cfg)
	if err == nil || !strings.Contains(err.Error(), "1079") || !strings.Contains(err.Error(), "--recover-candidate") || calls != 2 {
		t.Fatalf("expected recoverable failure: %v calls=%d", err, calls)
	}
	data, _ := os.ReadFile(filepath.Join(jobDir, "job.json"))
	var job WorkflowJob
	_ = json.Unmarshal(data, &job)
	if job.Status != "failed" || job.RecoveryCandidate != "draft.zip" || job.RecoverySHA256 == "" || job.InputTokens != 70 || job.OutputTokens != 5 {
		t.Fatalf("invalid failure metadata: %+v", job)
	}
	if _, err := workflowReview(jobDir); err == nil {
		t.Fatal("failed review exposed as completed")
	}
	recovered, err := recoverCandidate(jobDir)
	if err != nil {
		t.Fatal(err)
	}
	review, err := workflowReview(recovered)
	if err != nil || len(review.Files) != 1 {
		t.Fatalf("recovered review: %v %v", review, err)
	}
	data, _ = os.ReadFile(filepath.Join(recovered, "job.json"))
	var recoveredJob WorkflowJob
	_ = json.Unmarshal(data, &recoveredJob)
	if recoveredJob.ReviewWarning == "" || recoveredJob.InputTokens != 0 || calls != 2 {
		t.Fatal("recovery did not remain offline or warn")
	}
	live, _ := os.ReadFile(filepath.Join(root, "a.txt"))
	if string(live) != "original" {
		t.Fatal("recovery applied changes")
	}
	if err := os.WriteFile(filepath.Join(jobDir, "draft.zip"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverCandidate(jobDir); err == nil {
		t.Fatal("accepted tampered candidate")
	}
}

func TestExactTextPatchAndBudget(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.zip")
	out := filepath.Join(dir, "out.zip")
	original := "header\n" + strings.Repeat("unchanged line\n", 100) + "unique target\nfooter\n"
	zipFixture(t, input, map[string]string{"a.txt": strings.Repeat("filler\n", 10000), "z.txt": original})
	t.Setenv("PIPKIN_TEST_KEY", "fixture")
	t.Setenv("PIPKIN_TEXT_PATCHES", "")
	const budget = 5000
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var request struct {
			Messages  []chatMessage
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		total := 0
		for _, m := range request.Messages {
			total += len(m.Content)
		}
		if total > budget || request.MaxTokens != 1200 {
			t.Errorf("budget=%d max_tokens=%d", total, request.MaxTokens)
		}
		if !strings.Contains(request.Messages[0].Content, "patches") || !strings.Contains(request.Messages[1].Content, "unique target") {
			t.Error("missing patch prompt or priority context")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"changes\":[],\"patches\":[{\"path\":\"z.txt\",\"edits\":[{\"old\":\"unique target\",\"new\":\"updated target\"}]}]}"}}]}`)
	}))
	defer server.Close()
	ctx := context.WithValue(context.Background(), contextPriorityKey{}, map[string]bool{"z.txt": true})
	var omitted []string
	cfg := Config{Provider: "openai", BaseURL: server.URL, APIKeyEnv: "PIPKIN_TEST_KEY", Model: "mock", MaxContextBytes: budget, MaxOutputTokens: 1200}
	if err := sendOpenAI(ctx, cfg, dir, input, out, "Edit", &omitted, nil); err != nil {
		t.Fatal(err)
	}
	files, err := readArchive(out)
	if err != nil || string(files["z.txt"]) != strings.Replace(original, "unique target", "updated target", 1) || len(omitted) != 1 || omitted[0] != "a.txt" || requests != 1 {
		t.Fatalf("patch/omissions failed: %v %v", err, omitted)
	}
	zr, err := zip.OpenReader(input)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	entry := zipEntries(zr)["z.txt"]
	replacement := "new"
	for _, edits := range [][]textReplacement{{{Old: "unchanged line", New: &replacement}}, {{Old: "missing", New: &replacement}}, {{Old: "unique target", New: &replacement}, {Old: "target\nfooter", New: &replacement}}, {{Old: "unique target"}}} {
		if _, err := applyTextPatch(entry, textPatch{Path: "z.txt", Edits: edits}); err == nil {
			t.Fatal("accepted ambiguous/missing patch anchor")
		}
	}
	// A changed file that cannot fit must not generate a paid review call.
	ctx = context.WithValue(context.Background(), contextPriorityKey{}, map[string]bool{"a.txt": true})
	if err := sendOpenAI(ctx, cfg, dir, input, filepath.Join(dir, "bad.zip"), "Review", nil, nil); err == nil || requests != 1 {
		t.Fatalf("incomplete review made a request: %v calls=%d", err, requests)
	}
}
