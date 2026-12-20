package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func localStrataRoute(c Config) bool {
	u, e := url.Parse(c.BaseURL)
	return e == nil && validateAPIURL(c.BaseURL) == nil && net.ParseIP(u.Hostname()) != nil && net.ParseIP(u.Hostname()).IsLoopback() && strings.TrimRight(u.Path, "/") == "/v1"
}
func directStrataClient() (*http.Client, func()) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return &http.Client{Transport: t, CheckRedirect: providerHTTP.CheckRedirect}, t.CloseIdleConnections
}

type strataBenchSample struct {
	Arm, Model, Task, Status       string
	Trial                          int
	Warmup                         bool
	DurationMS                     int64
	PromptTokens, CompletionTokens *int
	TokensPerSecond                *float64
	ExactMatch                     *bool
	FinishReason                   string
	Error                          string `json:",omitempty"`
}
type strataBenchSummary struct {
	Arm, Profile, Model                                    string
	Attempts, Completed, UsageKnown, Checked, ExactMatches int
	MedianLatencyMS, MeanRequestTokensPerSecond            *float64
}
type strataBenchReport struct {
	Version                int
	Created, Suite, Note   string
	Repetitions, MaxTokens int
	Samples                []strataBenchSample
	Summaries              []strataBenchSummary
}
type strataBenchTask struct{ ID, Prompt, Expected string }

var strataBenchTasks = []strataBenchTask{
	{"exact", "Return exactly the text PIPKIN_OK and nothing else.", "PIPKIN_OK"},
	{"code", "Write a concise Go function named Reverse that reverses a slice of strings in place. Include a brief explanation.", ""},
}

func strataBenchRoute(name, provider string) (Config, error) {
	if !validRemoteID(name) {
		return Config{}, errors.New("choose a named provider profile")
	}
	c := loadProviderConfig(name)
	if c.configError != nil {
		return c, c.configError
	}
	if c.Provider != provider || !localStrataRoute(c) {
		return c, fmt.Errorf("%s benchmark requires a %s profile with a literal loopback /v1 URL", name, provider)
	}
	if c.APIKeyEnv != "" && os.Getenv(c.APIKeyEnv) == "" {
		return c, fmt.Errorf("missing key environment variable for %s", name)
	}
	return c, nil
}
func strataBenchRequest(ctx context.Context, client *http.Client, c Config, task strataBenchTask, trial, maxTokens int, warmup bool) (s strataBenchSample) {
	s = strataBenchSample{Arm: c.Provider, Model: c.Model, Task: task.ID, Trial: trial, Warmup: warmup, Status: "failed"}
	start := time.Now()
	defer func() {
		s.DurationMS = time.Since(start).Milliseconds()
		if s.Status == "completed" && s.CompletionTokens != nil {
			v := float64(*s.CompletionTokens) / time.Since(start).Seconds()
			s.TokensPerSecond = &v
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if c.MaxOutputTokens > 0 && maxTokens > c.MaxOutputTokens {
		s.Error = "request exceeds saved output limit"
		return
	}
	if err := checkTextBudget(c, "", []chatMessage{{Role: "user", Content: task.Prompt}}); err != nil {
		s.Error = err.Error()
		return
	}
	body, _ := json.Marshal(map[string]any{"model": c.Model, "messages": []map[string]string{{"role": "user", "content": task.Prompt}}, "max_tokens": maxTokens, "temperature": 0, "stream": false})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		s.Error = "invalid request"
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKeyEnv != "" {
		req.Header.Set("Authorization", "Bearer "+os.Getenv(c.APIKeyEnv))
	}
	resp, err := client.Do(req)
	if err != nil {
		s.Error = "request failed: " + err.Error()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		s.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return
	}
	var result struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			}
		}
		Usage *struct {
			PromptTokens     *int `json:"prompt_tokens"`
			CompletionTokens *int `json:"completion_tokens"`
		}
	}
	if err := decodeBoundedJSON(resp.Body, &result, 2<<20); err != nil {
		s.Error = "invalid response"
		return
	}
	if len(result.Choices) == 0 || strings.TrimSpace(result.Choices[0].Message.Content) == "" {
		s.Error = "no answer text"
		return
	}
	s.FinishReason = result.Choices[0].FinishReason
	if result.Usage != nil {
		if n := result.Usage.PromptTokens; n != nil && *n >= 0 && *n < 1<<30 {
			s.PromptTokens = n
		}
		if n := result.Usage.CompletionTokens; n != nil && *n >= 0 && *n < 1<<30 {
			s.CompletionTokens = n
		}
	}
	if task.Expected != "" {
		v := strings.TrimSpace(result.Choices[0].Message.Content) == task.Expected
		s.ExactMatch = &v
	}
	s.Status = "completed"
	return
}
func strataBenchSummaryFor(c Config, samples []strataBenchSample) strataBenchSummary {
	s := strataBenchSummary{Arm: c.Provider, Model: c.Model, Profile: c.ProviderProfile}
	var latencies []int64
	var throughput float64
	for _, v := range samples {
		if v.Arm != c.Provider || v.Warmup {
			continue
		}
		s.Attempts++
		if v.Status != "completed" {
			continue
		}
		s.Completed++
		latencies = append(latencies, v.DurationMS)
		if v.TokensPerSecond != nil {
			s.UsageKnown++
			throughput += *v.TokensPerSecond
		}
		if v.ExactMatch != nil {
			s.Checked++
			if *v.ExactMatch {
				s.ExactMatches++
			}
		}
	}
	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		n := len(latencies)
		v := float64(latencies[n/2])
		if n%2 == 0 {
			v = (v + float64(latencies[n/2-1])) / 2
		}
		s.MedianLatencyMS = &v
	}
	if s.UsageKnown > 0 {
		v := throughput / float64(s.UsageKnown)
		s.MeanRequestTokensPerSecond = &v
	}
	return s
}
func runStrataBenchmark(ctx context.Context, args []string, w io.Writer) error {
	f := flag.NewFlagSet("strata benchmark", flag.ContinueOnError)
	f.SetOutput(w)
	strata := f.String("strata-profile", "", "named local Strata profile")
	vllm := f.String("vllm-profile", "", "named local vLLM profile")
	runs := f.Int("runs", 3, "measured repetitions per task and arm")
	tokens := f.Int("max-tokens", 256, "identical output cap")
	confirm := f.Bool("confirm", false, "send bundled synthetic prompts to selected endpoints")
	if err := f.Parse(args); err != nil {
		return flagHelp(err)
	}
	if !*confirm || f.NArg() != 0 || *runs < 1 || *runs > 10 || *tokens < 16 || *tokens > 2048 || (*strata == "" && *vllm == "") {
		return errors.New("select one or both profiles, 1–10 runs, 16–2048 tokens and --confirm")
	}
	var cfgs []Config
	for _, arm := range [][2]string{{*strata, "strata"}, {*vllm, "vllm"}} {
		if arm[0] != "" {
			c, e := strataBenchRoute(arm[0], arm[1])
			if e != nil {
				return e
			}
			if c.MaxOutputTokens > 0 && *tokens > c.MaxOutputTokens {
				return errors.New("output cap exceeds a saved profile limit")
			}
			cfgs = append(cfgs, c)
		}
	}
	if len(cfgs) == 2 && strings.TrimRight(cfgs[0].BaseURL, "/") == strings.TrimRight(cfgs[1].BaseURL, "/") {
		return errors.New("benchmark arms require distinct endpoints")
	}
	client, closeClient := directStrataClient()
	defer closeClient()
	r := strataBenchReport{Version: 1, Created: time.Now().UTC().Format(time.RFC3339), Suite: "pipkin-strata-vllm-v1", Repetitions: *runs, MaxTokens: *tokens, Note: "Sequential synthetic requests, one warm-up per arm; reported completion tokens / end-to-end wall time, not decode speed or TTFT. Different models, caches, backend settings and concurrent GPU residency affect results."}
	// Warm each arm once, then alternate order by trial/task.
	for _, c := range cfgs {
		r.Samples = append(r.Samples, strataBenchRequest(ctx, client, c, strataBenchTask{"warmup", "Say hi.", ""}, 0, *tokens, true))
	}
	for i := 0; i < *runs && ctx.Err() == nil; i++ {
		for j, t := range strataBenchTasks {
			for k := range cfgs {
				if ctx.Err() != nil {
					break
				}
				c := cfgs[(k+i+j)%len(cfgs)]
				r.Samples = append(r.Samples, strataBenchRequest(ctx, client, c, t, i+1, *tokens, false))
			}
		}
	}
	for _, c := range cfgs {
		r.Summaries = append(r.Summaries, strataBenchSummaryFor(c, r.Samples))
	}
	dir := filepath.Join(outputDirectory(), "strata-benchmarks")
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	file, e := os.CreateTemp(dir, "report-*.json")
	if e != nil {
		return e
	}
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	e = errors.Join(enc.Encode(r), file.Close())
	if e != nil {
		return e
	}
	fmt.Fprintf(w, "Report: %s\n", file.Name())
	enc = json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if e := enc.Encode(r); e != nil {
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, s := range r.Summaries {
		if s.Completed != s.Attempts {
			return errors.New("one or more measured requests failed; inspect report")
		}
	}
	return nil
}
