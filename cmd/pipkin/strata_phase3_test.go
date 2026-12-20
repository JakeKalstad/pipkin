package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStrataHardwareScreening(t *testing.T) {
	ptr := func(v int64) *int64 { return &v }
	h := strataHardware{RAMTotalMiB: ptr(32 * 1024), RAMAvailableMiB: ptr(28 * 1024), DiskFreeMiB: ptr(100 * 1024),
		GPUs: []strataGPU{{TotalMiB: ptr(8 * 1024), FreeMiB: ptr(7 * 1024)}, {TotalMiB: ptr(8 * 1024), FreeMiB: ptr(7 * 1024)}}}
	got := strataRecommendations(h)
	if !got[0].Eligible || got[1].Eligible || !got[3].Eligible {
		t.Fatalf("unexpected recommendations: %+v", got)
	}
	h.DiskFreeMiB = nil
	for _, r := range strataRecommendations(h) {
		if r.Eligible {
			t.Fatal("unknown disk should not pass")
		}
	}
	h.DiskFreeMiB = ptr(100 * 1024)
	h.GPUs = nil
	for _, r := range strataRecommendations(h) {
		if r.Eligible {
			t.Fatal("unknown GPU should not pass")
		}
	}
}

func TestStrataBenchmarkAndTelemetry(t *testing.T) {
	var requests [2][]string
	server := func(i int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/telemetry" {
				fmt.Fprintf(w, `{"schema_version":1,"sampled_at":%d,"model":{"id":"fixture","loaded":true},"rates":{"answer_tok_s":12.5}}`, time.Now().Unix())
				return
			}
			if r.URL.Path != "/v1/chat/completions" {
				t.Errorf("wrong path %s", r.URL.Path)
				w.WriteHeader(400)
				return
			}
			var req struct {
				Model       string
				Messages    []chatMessage
				MaxTokens   int `json:"max_tokens"`
				Temperature float64
				Stream      bool
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture" || len(req.Messages) != 1 || req.MaxTokens != 64 || req.Stream || req.Temperature != 0 {
				t.Errorf("bad request %+v: %v", req, err)
				w.WriteHeader(400)
				return
			}
			requests[i] = append(requests[i], req.Messages[0].Content)
			fmt.Fprint(w, `{"choices":[{"message":{"content":"PIPKIN_OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`)
		}))
	}
	a, b := server(0), server(1)
	defer a.Close()
	defer b.Close()
	cfg := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("PIPKIN_CONFIG", cfg)
	t.Setenv("PIPKIN_OUTPUT_DIR", t.TempDir())
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`{"provider_profiles":{"s":{"provider":"strata","model":"fixture","base_url":%q},"v":{"provider":"vllm","model":"fixture","base_url":%q},"remote":{"provider":"strata","model":"fixture","base_url":"https://example.com/v1"}}}`, a.URL+"/v1", b.URL+"/v1")), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	args := []string{"--strata-profile", "s", "--vllm-profile", "v", "--runs", "2", "--max-tokens", "64", "--confirm"}
	if err := runStrataBenchmark(context.Background(), args, &out); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	header, data, ok := strings.Cut(out.String(), "\n")
	if !ok {
		t.Fatal(out.String())
	}
	reportBytes, err := os.ReadFile(strings.TrimPrefix(header, "Report: "))
	if err != nil || string(reportBytes) != data {
		t.Fatalf("missing report: %v", err)
	}
	var report strataBenchReport
	if err := json.Unmarshal([]byte(data), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Samples) != 10 || len(report.Summaries) != 2 {
		t.Fatalf("unexpected report %+v", report)
	}
	for _, s := range report.Summaries {
		if s.Completed != 4 || s.ExactMatches != 2 || s.UsageKnown != 4 || s.MedianLatencyMS == nil {
			t.Fatalf("%+v", s)
		}
	}
	if strings.Join(requests[0], "|") != strings.Join(requests[1], "|") {
		t.Fatal("unequal benchmark workloads")
	}
	if _, err := strataBenchRoute("remote", "strata"); err == nil {
		t.Fatal("remote benchmark allowed")
	}
	telemetry, err := readStrataTelemetry(context.Background(), "s")
	if err != nil || telemetry.Model.ID != "fixture" || telemetry.Rates.Answer == nil {
		t.Fatalf("bad telemetry %+v %v", telemetry, err)
	}
}

func TestStrataWebPlanApproval(t *testing.T) {
	t.Setenv("PIPKIN_MODEL_LAB_WEB", "1")
	t.Setenv("PIPKIN_STRATA_WEB", "1")
	t.Setenv("PIPKIN_WEB_CONTAINER", "")
	s := &strataWebState{run: func(_ context.Context, args []string, _ string, out, _ io.Writer) error {
		fmt.Fprint(out, "fixture upstream plan")
		return nil
	}}
	post := func(v url.Values) int {
		r := httptest.NewRequest("POST", "/strata", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		s.page(w, r, "token", func(w http.ResponseWriter, r *http.Request) bool {
			_ = r.ParseForm()
			if r.PostForm.Get("csrf") != "token" {
				http.Error(w, "forbidden", 403)
				return false
			}
			return true
		})
		return w.Code
	}
	if code := post(url.Values{"action": {"plan"}}); code != 403 {
		t.Fatal(code)
	}
	if code := post(url.Values{"action": {"start"}, "csrf": {"token"}, "confirm": {"yes"}}); code != 409 {
		t.Fatal(code)
	}
	form := url.Values{"action": {"plan"}, "csrf": {"token"}, "name": {"fixture"}, "candidate": {"inkling-2-mini|SQ-10"}}
	if code := post(form); code != 303 {
		t.Fatal(code)
	}
	var id string
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		s.mu.Lock()
		id = s.planID
		status := s.status
		s.mu.Unlock()
		if id != "" {
			break
		}
		if strings.HasPrefix(status, "Failed") {
			t.Fatal(status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("missing plan")
	}
	if code := post(url.Values{"action": {"start"}, "csrf": {"token"}, "confirm": {"yes"}, "plan-id": {"wrong"}}); code != 409 {
		t.Fatal(code)
	}
	t.Setenv("PIPKIN_STRATA_WEB", "")
	if code := post(url.Values{"action": {"start"}, "csrf": {"token"}, "confirm": {"yes"}, "plan-id": {id}}); code != 403 {
		t.Fatal(code)
	}
	for _, view := range []string{"", "hardware"} {
		var buf bytes.Buffer
		err := strataWebPage.Execute(&buf, strataWebView{Enabled: true, View: view, PlanID: id, Recommendations: strataRecommendations(strataHardware{}), Benchmark: &strataBenchReport{Summaries: []strataBenchSummary{{Arm: "strata"}}}})
		if err != nil || !strings.Contains(buf.String(), "</html>") {
			t.Fatalf("template: %v", err)
		}
	}
}
