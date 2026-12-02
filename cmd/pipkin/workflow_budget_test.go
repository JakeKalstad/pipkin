package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func budgetMockConfig(server *httptest.Server) Config {
	return Config{Provider: "openai", BaseURL: server.URL, Model: "mock", APIKeyEnv: "PIPKIN_BUDGET_TEST_KEY", MaxContextBytes: 160000, MaxOutputTokens: 256, TokenPrices: map[string]TokenRates{"openai/mock": {Input: 2, Output: 5, CacheRead: 0.5, CacheWrite: 3}}}
}
func quietBudgetContext() context.Context {
	return withWorkflowEvents(context.Background(), func(workflowEvent) {})
}
func TestWorkflowBudgetReservesReconcilesAndStops(t *testing.T) {
	t.Setenv("PIPKIN_BUDGET_TEST_KEY", "test")
	t.Setenv("LANGFUSE_BASE_URL", "")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `{"model":"mock-revision","usage":{"prompt_tokens":40,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":20}},"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer server.Close()
	cfg := budgetMockConfig(server)
	job := &WorkflowJob{Budget: &BudgetState{Limits: WorkflowBudget{MaxTokens: 10000, MaxCostMicros: 10000, MaxCalls: 2}}}
	ctx := quietBudgetContext()
	for i := 0; i < 2; i++ {
		if _, e := chatCompletion(ctx, cfg, "system", "test", job); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := chatCompletion(ctx, cfg, "system", "test", job); e == nil || !strings.Contains(e.Error(), "call limit") {
		t.Fatalf("expected call budget rejection: %v", e)
	}
	if calls != 2 || len(job.ModelCalls) != 2 || job.InputTokens != 80 || job.OutputTokens != 10 || job.Budget.ReservedTokens != 0 {
		t.Fatalf("incorrect ledger: %+v", job)
	}
	tokens, cost := job.budgetTotals()
	if tokens != 90 || cost != 150 || job.ModelCalls[0].ResponseModel != "mock-revision" || !job.ModelCalls[0].CacheUsageKnown {
		t.Fatalf("wrong accounting: %d %d %+v", tokens, cost, job.ModelCalls)
	}
}
func TestWorkflowBudgetRejectsBeforeNetwork(t *testing.T) {
	t.Setenv("PIPKIN_BUDGET_TEST_KEY", "test")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer server.Close()
	cfg := budgetMockConfig(server)
	for _, b := range []WorkflowBudget{{MaxTokens: 1}, {MaxCostMicros: 1}} {
		j := &WorkflowJob{Budget: &BudgetState{Limits: b}}
		if _, e := chatCompletion(quietBudgetContext(), cfg, "system", "test", j); e == nil {
			t.Fatal("admission should reject")
		}
		if j.Budget.StopReason == "" || len(j.ModelCalls) != 0 {
			t.Fatal("budget denial was not recorded")
		}
	}
	cfg.TokenPrices = nil
	j := &WorkflowJob{Budget: &BudgetState{Limits: WorkflowBudget{MaxCostMicros: 10000}}}
	if _, e := chatCompletion(quietBudgetContext(), cfg, "system", "test", j); e == nil || !strings.Contains(e.Error(), "missing or invalid token prices") {
		t.Fatalf("expected missing price: %v", e)
	}
	if calls != 0 {
		t.Fatal("budget rejection sent a network request")
	}
}
func TestWorkflowBudgetUnknownUsageRetainsReservation(t *testing.T) {
	t.Setenv("PIPKIN_BUDGET_TEST_KEY", "test")
	t.Setenv("LANGFUSE_BASE_URL", "")
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `{"usage":{},"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer server.Close()
	cfg := budgetMockConfig(server)
	j := &WorkflowJob{Budget: &BudgetState{Limits: WorkflowBudget{MaxTokens: 10000, MaxCalls: 3}}}
	ctx := quietBudgetContext()
	if _, e := chatCompletion(ctx, cfg, "system", "test", j); e == nil {
		t.Fatal("missing usage must fail closed")
	}
	if j.Budget.ReservedTokens <= 0 || len(j.ModelCalls) != 1 || j.ModelCalls[0].UsageKnown || !j.ModelCalls[0].Failed {
		t.Fatalf("missing reservation: %+v", j)
	}
	if _, e := chatCompletion(ctx, cfg, "system", "test", j); e == nil || calls != 1 {
		t.Fatal("subsequent request must not dispatch")
	}
}
func TestWorkflowBudgetAnthropicCacheWrite(t *testing.T) {
	t.Setenv("PIPKIN_BUDGET_TEST_KEY", "test")
	t.Setenv("LANGFUSE_BASE_URL", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model":"claude-test","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":20,"cache_creation_input_tokens":30},"content":[{"type":"text","text":"OK"}]}`)
	}))
	defer server.Close()
	cfg := budgetMockConfig(server)
	cfg.Provider = "anthropic"
	cfg.TokenPrices = map[string]TokenRates{"anthropic/mock": {Input: 2, Output: 5, CacheRead: 0.5, CacheWrite: 3}}
	j := &WorkflowJob{Budget: &BudgetState{Limits: WorkflowBudget{MaxTokens: 10000, MaxCostMicros: 10000}}}
	if _, e := chatCompletion(quietBudgetContext(), cfg, "system", "test", j); e != nil {
		t.Fatal(e)
	}
	tokens, cost := j.budgetTotals()
	if tokens != 65 || cost != 145 || j.CacheWriteTokens != 30 || j.CachedTokens != 20 {
		t.Fatalf("incorrect cache pricing: %d %d %+v", tokens, cost, j)
	}
}
func TestWorkflowStageModelRoutingAndBudget(t *testing.T) {
	t.Setenv("PIPKIN_BUDGET_TEST_KEY", "test")
	t.Setenv("LANGFUSE_BASE_URL", "")
	t.Setenv("PIPKIN_MODEL_LAB_USE_ACTIVE_EDITS", "0")
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&p)
		got = append(got, p.Model)
		switch p.Model {
		case "planner":
			fmt.Fprint(w, `{"usage":{"prompt_tokens":20,"completion_tokens":5},"choices":[{"message":{"content":"Plan"}}]}`)
		case "writer":
			fmt.Fprint(w, `{"usage":{"prompt_tokens":20,"completion_tokens":5},"choices":[{"message":{"content":"{\"changes\":[{\"path\":\"a.txt\",\"content\":\"new\"}]}"}}]}`)
		case "reviewer":
			fmt.Fprint(w, `{"usage":{"input_tokens":20,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},"content":[{"type":"text","text":"{\"changes\":[]}"}]}`)
		default:
			t.Errorf("unexpected model %s", p.Model)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	root := t.TempDir()
	out := t.TempDir()
	if e := os.WriteFile(filepath.Join(root, "a.txt"), []byte("old"), 0600); e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(out, "input.zip")
	result := filepath.Join(out, "result.zip")
	if e := writeZip(root, []*Node{{rel: "a.txt", name: "a.txt"}}, input); e != nil {
		t.Fatal(e)
	}
	cfg := budgetMockConfig(server)
	cfg.Model = "writer"
	cfg.WorkflowBudget = WorkflowBudget{MaxTokens: 100000, MaxCalls: 3}
	cfg.ProviderProfiles = map[string]ProviderProfile{"local-plan": {Provider: "openai", Model: "planner", BaseURL: server.URL, APIKeyEnv: cfg.APIKeyEnv}, "audit": {Provider: "anthropic", Model: "reviewer", BaseURL: server.URL, APIKeyEnv: cfg.APIKeyEnv}}
	p := AgentProfile{Runner: "builtin", ReviewPasses: 1, PlanFocus: "plan", StageProviders: map[string]string{"plan": "local-plan", "review": "audit"}}
	j := &WorkflowJob{Agentic: true, AgentProfile: "builtin", Model: "writer"}
	if e := runAgenticDelivery(quietBudgetContext(), cfg, root, input, result, "change a.txt", p, j); e != nil {
		t.Fatal(e)
	}
	if strings.Join(got, ",") != "planner,writer,reviewer" || len(j.ModelCalls) != 3 || j.ModelCalls[2].Provider != "anthropic" || j.Model != "writer" {
		t.Fatalf("unexpected routing: %v %+v", got, j.ModelCalls)
	}
	entries, e := readArchive(result)
	if e != nil || string(entries["a.txt"]) != "new" {
		t.Fatalf("bad result: %v %v", entries, e)
	}
}
func TestBenchmarkFrozenPairedRuns(t *testing.T) {
	t.Setenv("PIPKIN_BUDGET_TEST_KEY", "test")
	t.Setenv("LANGFUSE_BASE_URL", "")
	t.Setenv("PIPKIN_AGENT_PROFILE", "project")
	t.Setenv("PIPKIN_MODEL_LAB_USE_ACTIVE_EDITS", "1")
	calls := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&p)
		calls[p.Model]++
		response := `{"changes":[{"path":"a.txt","content":"new"}]}`
		if p.Model == "b" {
			response = `{"changes":[]}`
			if calls[p.Model]%2 == 1 {
				response = "invalid JSON"
			}
		}
		fmt.Fprintf(w, `{"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":20}},"choices":[{"message":{"content":%q}}]}`, response)
	}))
	defer server.Close()
	root := t.TempDir()
	out := t.TempDir()
	t.Setenv("PIPKIN_OUTPUT_DIR", out)
	config := filepath.Join(out, "config.json")
	t.Setenv("PIPKIN_CONFIG", config)
	cfg := Config{ProviderProfiles: map[string]ProviderProfile{"a": {Provider: "openai", BaseURL: server.URL, Model: "a", APIKeyEnv: "PIPKIN_BUDGET_TEST_KEY", MaxOutputTokens: 128}, "b": {Provider: "openai", BaseURL: server.URL, Model: "b", APIKeyEnv: "PIPKIN_BUDGET_TEST_KEY", MaxOutputTokens: 128}}, TokenPrices: map[string]TokenRates{"openai/a": {Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 1}, "openai/b": {Input: 2, Output: 3, CacheRead: 0.5, CacheWrite: 2}}}
	raw, _ := json.Marshal(cfg)
	if e := os.WriteFile(config, raw, 0600); e != nil {
		t.Fatal(e)
	}
	for path, body := range map[string]string{"a.txt": "old", "prompt.txt": "replace a.txt with new"} {
		if e := os.WriteFile(filepath.Join(root, path), []byte(body), 0600); e != nil {
			t.Fatal(e)
		}
	}
	spec := benchmarkSpec{Seed: 42, Repetitions: 2, Budget: WorkflowBudget{MaxTokens: 100000, MaxCalls: 3, MaxCostMicros: 100000}, Tasks: []benchmarkTask{{ID: "edit", Root: root, Files: []string{"a.txt"}, PromptFile: filepath.Join(root, "prompt.txt"), ExpectedFiles: map[string]string{"a.txt": "new"}, ExactOutput: true}}, Arms: []benchmarkArm{{ID: "A", ProviderProfile: "a"}, {ID: "B", ProviderProfile: "b"}}}
	specFile := filepath.Join(out, "spec.json")
	raw, _ = json.Marshal(spec)
	if e := os.WriteFile(specFile, raw, 0600); e != nil {
		t.Fatal(e)
	}
	var stdout bytes.Buffer
	if e := runBenchmark([]string{"--spec", specFile}, &stdout); e != nil || len(calls) != 0 {
		t.Fatalf("dry run: %v", e)
	}
	if e := runBenchmark([]string{"--spec", specFile, "--confirm-send"}, &stdout); e != nil {
		t.Fatalf("benchmark: %v %s", e, stdout.String())
	}
	reports, _ := filepath.Glob(filepath.Join(out, "benchmarks", "*", "report.json"))
	if len(reports) != 1 {
		t.Fatalf("reports %v", reports)
	}
	raw, e := os.ReadFile(reports[0])
	if e != nil {
		t.Fatal(e)
	}
	var report benchmarkReport
	if e = json.Unmarshal(raw, &report); e != nil {
		t.Fatal(e)
	}
	a, b := report.Arms["A"], report.Arms["B"]
	if report.Status != "completed" || len(report.Runs) != 4 || a.QualityPassed != 2 || b.QualityPassed != 0 || b.Retries != 2 || b.RejectedOutputs != 2 || a.Input != 200 || b.Input != 400 || a.TotalCostMicros == nil || a.CacheHitFraction == nil || *a.CacheHitFraction != 1 {
		t.Fatalf("bad report: %+v %+v", a, b)
	}
	for _, r := range report.Runs {
		if r.InputSHA256 != report.Runs[0].InputSHA256 || r.Status != "completed" {
			t.Fatalf("not paired: %+v", r)
		}
	}
	original, _ := os.ReadFile(filepath.Join(root, "a.txt"))
	if string(original) != "old" {
		t.Fatal("benchmark modified original workspace")
	}
}
