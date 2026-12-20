package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Keep the web UI server-rendered. A successful bounded, recent upstream
// preview is required before the exact same configuration may be launched.
type strataWebLog struct {
	mu        sync.Mutex
	text      []byte
	truncated bool
}

func (l *strataWebLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	const limit = 128 << 10
	if len(p) >= limit {
		l.text = append(l.text[:0], p[len(p)-limit:]...)
		l.truncated = true
	} else {
		if n := len(l.text) + len(p) - limit; n > 0 {
			l.text = append(l.text[:0], l.text[n:]...)
			l.truncated = true
		}
		l.text = append(l.text, p...)
	}
	return len(p), nil
}
func (l *strataWebLog) snapshot() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.text), l.truncated
}

type strataWebState struct {
	mu                 sync.Mutex
	cancel             context.CancelFunc
	status, action     string
	log                *strataWebLog
	planArgs           []string
	planID, planOutput string
	planTime           time.Time
	benchmark          *strataBenchReport
	benchmarkPath      string
	run                strataRunner // optional test fixture; real web uses executeStrata
}
type strataProfileChoice struct{ Name, Model string }
type strataTelemetry struct {
	SchemaVersion int     `json:"schema_version"`
	Version       int     `json:"version"`
	Schema        int     `json:"schema"`
	SampledAt     float64 `json:"sampled_at"`
	Model         struct {
		ID      string
		Loaded  *bool
		Context *int64
	}
	Instance struct{ ID, State string }
	Work     struct{ Active, Queued, Waiting *int64 }
	Rates    struct {
		Answer  *float64 `json:"answer_tok_s"`
		Prefill *float64 `json:"prefill_tok_s"`
	}
	RAM struct{ Used, Total *int64 }
}

func (t strataTelemetry) validVersion() bool {
	seen := false
	for _, n := range []int{t.SchemaVersion, t.Version, t.Schema} {
		if n != 0 {
			if n != 1 {
				return false
			}
			seen = true
		}
	}
	return seen
}

type strataWebView struct {
	Token, View, Status, Action, Log, PlanID, PlanOutput, InstallerDigest, InstallerPath, Runtime, TelemetryError, Profile string
	Enabled, Mutations, Running, Truncated, InstallReady                                                                   bool
	Hardware                                                                                                               strataHardware
	Recommendations                                                                                                        []strataRecommendation
	StrataProfiles, VLLMProfiles                                                                                           []strataProfileChoice
	Telemetry                                                                                                              *strataTelemetry
	DefaultCandidate, BenchmarkPath                                                                                        string
	Benchmark                                                                                                              *strataBenchReport
}

//go:embed strata_web.html
var strataWebHTML string
var strataWebPage = template.Must(template.New("strata").Funcs(template.FuncMap{"memory": formatMiB, "metric": formatMetric, "rate": formatRate, "boolean": func(b *bool) string {
	if b == nil {
		return "unknown"
	}
	if *b {
		return "yes"
	}
	return "no"
}}).Parse(strataWebHTML))

func strataWebEnabled() bool {
	return !zdrActive() && os.Getenv("PIPKIN_MODEL_LAB_WEB") == "1" && os.Getenv("PIPKIN_WEB_CONTAINER") != "1"
}
func strataWebMutations() bool { return strataWebEnabled() && os.Getenv("PIPKIN_STRATA_WEB") == "1" }
func strataInstallerSettings() (path, digest string, ok bool) {
	path = os.Getenv("PIPKIN_STRATA_INSTALLER")
	digest = os.Getenv("PIPKIN_STRATA_INSTALLER_SHA256")
	b, e := hex.DecodeString(digest)
	return path, digest, filepath.IsAbs(path) && e == nil && len(b) == 32
}
func strataWebProfiles() (a, b []strataProfileChoice) {
	raw, e := readProfileConfig(configPath())
	if e != nil {
		return
	}
	var s profileSettings
	if json.Unmarshal(raw, &s) != nil {
		return
	}
	for name, p := range s.ProviderProfiles {
		c, e := consoleProfileRoute(p)
		if e != nil || !localStrataRoute(c) || !validRemoteID(name) {
			continue
		}
		v := strataProfileChoice{name, p.Model}
		switch p.Provider {
		case "strata":
			a = append(a, v)
		case "vllm":
			b = append(b, v)
		}
	}
	sort.Slice(a, func(i, j int) bool { return a[i].Name < a[j].Name })
	sort.Slice(b, func(i, j int) bool { return b[i].Name < b[j].Name })
	return
}
func readStrataTelemetry(ctx context.Context, profile string) (*strataTelemetry, error) {
	c, e := strataBenchRoute(profile, "strata")
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	client, closeClient := directStrataClient()
	defer closeClient()
	req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(c.BaseURL, "/")+"/telemetry", nil)
	if e != nil {
		return nil, e
	}
	if c.APIKeyEnv != "" {
		req.Header.Set("Authorization", "Bearer "+os.Getenv(c.APIKeyEnv))
	}
	res, e := client.Do(req)
	if e != nil {
		return nil, errors.New("Strata telemetry unreachable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("Strata telemetry HTTP %d", res.StatusCode)
	}
	var t strataTelemetry
	if e := decodeBoundedJSON(res.Body, &t, 2<<20); e != nil || !t.validVersion() {
		return nil, errors.New("unsupported or invalid telemetry schema")
	}
	now := float64(time.Now().UnixNano()) / 1e9
	if t.SampledAt <= 0 || now-t.SampledAt > 30 || t.SampledAt-now > 10 {
		return nil, errors.New("telemetry sample is stale or clock is invalid")
	}
	return &t, nil
}
func strataPlanForm(r *http.Request) ([]string, error) {
	get := func(n string) string { return strings.TrimSpace(r.PostForm.Get(n)) }
	name := get("name")
	if !validStrataLaunchName(name) {
		return nil, errors.New("invalid launch name")
	}
	args := []string{"--name", name}
	if path := get("model-path"); path != "" {
		if !filepath.IsAbs(path) {
			return nil, errors.New("model path must be absolute")
		}
		args = append(args, "--model-path="+path)
	} else {
		family, model, ok := strings.Cut(get("candidate"), "|")
		if !ok || family == "" || model == "" {
			return nil, errors.New("choose a model")
		}
		found := false
		for _, c := range strataCandidates {
			if family == c.Family && model == c.Model {
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("unknown catalog choice; use CLI for other model variants")
		}
		args = append(args, "--family="+family, "--model="+model)
	}
	for _, key := range []string{"context", "parallel", "port", "context-bytes", "output-tokens"} {
		if v := get(key); v != "" {
			if _, e := strconv.Atoi(v); e != nil {
				return nil, fmt.Errorf("invalid %s", key)
			}
			args = append(args, "--"+key+"="+v)
		}
	}
	for _, key := range []string{"data-dir", "gpu", "api-model", "key-env"} {
		if v := get(key); v != "" {
			args = append(args, "--"+key+"="+v)
		}
	}
	return args, nil
}
func (s *strataWebState) jobLocked(action string, args []string) {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.action = action
	s.status = "Running " + action
	s.log = &strataWebLog{}
	log := s.log
	runner := s.run
	if runner == nil {
		runner = executeStrata
	}
	go func() {
		err := strataRuntime(ctx, args, log, log, runner)
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.cancel = nil
		if action == "benchmark" {
			snapshot, truncated := log.snapshot()
			if !truncated {
				if header, payload, ok := strings.Cut(snapshot, "\n"); ok && strings.HasPrefix(header, "Report: ") {
					var report strataBenchReport
					if json.Unmarshal([]byte(payload), &report) == nil {
						s.benchmark = &report
						s.benchmarkPath = strings.TrimPrefix(header, "Report: ")
					}
				}
			}
		}
		if err != nil {
			s.status = "Failed or cancelled: " + err.Error()
			return
		}
		s.status = "Completed " + action
		if action == "plan" {
			snapshot, truncated := log.snapshot()
			if truncated {
				s.status = "Plan output too large; use CLI to review the entire plan"
				return
			}
			var id [16]byte
			if _, e := rand.Read(id[:]); e != nil {
				s.status = "Unable to prepare plan approval"
				return
			}
			s.planID = hex.EncodeToString(id[:])
			s.planOutput = snapshot
			s.planArgs = append([]string(nil), args[1:]...)
			s.planTime = time.Now()
		}
	}()
}
func (s *strataWebState) page(w http.ResponseWriter, r *http.Request, token string, protected func(http.ResponseWriter, *http.Request) bool) {
	if zdrActive() {
		http.Error(w, "Unavailable in retention mode", 403)
		return
	}
	enabled, mutations := strataWebEnabled(), strataWebMutations()
	if r.Method == "POST" {
		if !enabled {
			http.Error(w, "Enable Model Lab web execution first", 403)
			return
		}
		if !protected(w, r) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		action := r.PostForm.Get("action")
		if action == "cancel" {
			if s.cancel != nil {
				s.cancel()
			}
			http.Redirect(w, r, "/strata", 303)
			return
		}
		if s.cancel != nil {
			http.Error(w, "A Strata job is already running", 409)
			return
		}
		var args []string
		switch action {
		case "plan":
			var e error
			args, e = strataPlanForm(r)
			if e != nil {
				http.Error(w, e.Error(), 400)
				return
			}
			s.planID = ""
			s.planArgs = nil
			s.planOutput = ""
			args = append([]string{"plan"}, args...)
		case "start":
			if !mutations || r.PostForm.Get("confirm") != "yes" {
				http.Error(w, "Runtime mutation opt-in and confirmation required", 403)
				return
			}
			if s.planID == "" || r.PostForm.Get("plan-id") != s.planID || time.Since(s.planTime) > 10*time.Minute {
				http.Error(w, "Preview the exact launch configuration again", 409)
				return
			}
			args = append([]string{"start"}, s.planArgs...)
			args = append(args, "--confirm-download")
			s.planID = ""
			s.planArgs = nil
			s.planOutput = ""
		case "install":
			path, digest, ok := strataInstallerSettings()
			if !mutations || !ok || r.PostForm.Get("confirm") != "yes" {
				http.Error(w, "Configure a reviewed installer and confirm execution", 403)
				return
			}
			args = []string{"install", "--script", path, "--sha256", digest, "--confirm"}
		case "status", "stop":
			name := strings.TrimSpace(r.PostForm.Get("name"))
			if !validStrataLaunchName(name) || (action == "stop" && (!mutations || r.PostForm.Get("confirm") != "yes")) {
				http.Error(w, "Named stop requires runtime mutation opt-in and confirmation", 403)
				return
			}
			args = []string{action, "--name", name}
			if action == "stop" {
				args = append(args, "--confirm")
			}
		case "doctor", "models", "downloads":
			args = []string{action}
		case "benchmark":
			if r.PostForm.Get("confirm") != "yes" {
				http.Error(w, "Confirm synthetic benchmark requests", 403)
				return
			}
			args = []string{"benchmark", "--confirm"}
			for _, key := range []string{"strata-profile", "vllm-profile", "runs", "max-tokens"} {
				if v := strings.TrimSpace(r.PostForm.Get(key)); v != "" {
					args = append(args, "--"+key+"="+v)
				}
			}
		default:
			http.Error(w, "Unknown Strata operation", 400)
			return
		}
		s.jobLocked(action, args)
		http.Redirect(w, r, "/strata", 303)
		return
	}
	if r.Method != "GET" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	v := strataWebView{Token: token, Enabled: enabled, Mutations: mutations}
	if r.URL.Query().Get("view") == "hardware" {
		v.View = "hardware"
	}
	if enabled {
		if p, e := strataExecutable(); e == nil {
			v.Runtime = p
		} else {
			v.Runtime = e.Error()
		}
		v.Hardware = readStrataHardware(r.Context())
		v.Recommendations = strataRecommendations(v.Hardware)
		for _, rec := range v.Recommendations {
			if rec.Eligible {
				v.DefaultCandidate = rec.Family + "|" + rec.Model
				break
			}
		}
		v.StrataProfiles, v.VLLMProfiles = strataWebProfiles()
		v.InstallerPath, v.InstallerDigest, v.InstallReady = strataInstallerSettings()
		if v.View == "hardware" {
			v.Profile = r.URL.Query().Get("profile")
			if v.Profile == "" && len(v.StrataProfiles) > 0 {
				v.Profile = v.StrataProfiles[0].Name
			}
			if v.Profile != "" {
				t, e := readStrataTelemetry(r.Context(), v.Profile)
				if e != nil {
					v.TelemetryError = e.Error()
				} else {
					v.Telemetry = t
				}
			} else {
				v.TelemetryError = "Connect a local Strata profile to view its live serving telemetry."
			}
		}
		s.mu.Lock()
		v.Benchmark, v.BenchmarkPath = s.benchmark, s.benchmarkPath
		v.Status = s.status
		v.Action = s.action
		v.Running = s.cancel != nil
		if s.log != nil {
			v.Log, v.Truncated = s.log.snapshot()
		}
		if s.planID != "" && time.Since(s.planTime) <= 10*time.Minute {
			v.PlanID = s.planID
			v.PlanOutput = s.planOutput
		}
		s.mu.Unlock()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	_ = strataWebPage.Execute(w, v)
}

var _ io.Writer = (*strataWebLog)(nil)
