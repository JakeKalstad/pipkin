package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// Each task is snapshotted before any model call. All arms use the same input,
// prompt and task profile; generated code is never executed or applied.
type benchmarkTask struct {
	ID              string            `json:"id"`
	Root            string            `json:"root"`
	Files           []string          `json:"files"`
	PromptFile      string            `json:"prompt_file"`
	ProjectProfile  string            `json:"project_profile,omitempty"`
	Agentic         bool              `json:"agentic"`
	ExpectedFiles   map[string]string `json:"expected_files,omitempty"`
	ExpectedDeleted []string          `json:"expected_deleted,omitempty"`
	ExactOutput     bool              `json:"exact_output,omitempty"`
}
type benchmarkArm struct {
	ID              string `json:"id"`
	ProviderProfile string `json:"provider_profile"`
	AgentProfile    string `json:"agent_profile,omitempty"`
}
type benchmarkSpec struct {
	Seed             int64           `json:"seed"`
	Repetitions      int             `json:"repetitions"`
	Budget           WorkflowBudget  `json:"workflow_budget"`
	ExperimentBudget WorkflowBudget  `json:"experiment_budget"`
	Tasks            []benchmarkTask `json:"tasks"`
	Arms             []benchmarkArm  `json:"arms"`
}
type benchmarkRun struct {
	Task         string       `json:"task"`
	Arm          string       `json:"arm"`
	Trial        int          `json:"trial"`
	JobDir       string       `json:"job_dir,omitempty"`
	InputSHA256  string       `json:"input_sha256"`
	PromptSHA256 string       `json:"prompt_sha256"`
	DurationMS   int64        `json:"duration_ms"`
	Status       string       `json:"status"`
	Error        string       `json:"error,omitempty"`
	QualityPass  *bool        `json:"quality_pass,omitempty"`
	Job          *WorkflowJob `json:"job,omitempty"`
}
type benchmarkSummary struct {
	Runs              int      `json:"runs"`
	Completed         int      `json:"completed"`
	Calls             int      `json:"calls"`
	UnknownUsageCalls int      `json:"unknown_usage_calls"`
	UnknownPriceCalls int      `json:"unknown_price_calls"`
	FailedCalls       int      `json:"failed_calls"`
	Retries           int      `json:"format_retries"`
	Fallbacks         int      `json:"archive_fallbacks"`
	CacheKnownCalls   int      `json:"cache_known_calls"`
	CacheHitCalls     int      `json:"cache_hit_calls"`
	CacheHitFraction  *float64 `json:"cache_hit_fraction,omitempty"`
	RejectedOutputs   int      `json:"rejected_outputs"`
	Input             int64    `json:"reported_input_tokens"`
	Output            int64    `json:"reported_output_tokens"`
	CacheRead         int64    `json:"reported_cache_read_tokens"`
	CacheWrite        int64    `json:"reported_cache_write_tokens"`
	KnownCostMicros   int64    `json:"estimated_known_token_cost_micros"`
	TotalCostMicros   *int64   `json:"estimated_total_token_cost_micros,omitempty"`
	CacheReadFraction *float64 `json:"cache_read_fraction,omitempty"`
	RetryFraction     *float64 `json:"format_retry_fraction,omitempty"`
	QualityChecked    int      `json:"quality_checked"`
	QualityPassed     int      `json:"quality_passed"`
	DurationMS        int64    `json:"total_duration_ms"`
}
type benchmarkReport struct {
	Version      int                         `json:"version"`
	Created      string                      `json:"created"`
	Spec         benchmarkSpec               `json:"spec"`
	ConfigSHA256 string                      `json:"config_sha256"`
	Runs         []benchmarkRun              `json:"runs"`
	Arms         map[string]benchmarkSummary `json:"arms"`
	Status       string                      `json:"status"`
	StopReason   string                      `json:"stop_reason,omitempty"`
}

func benchmarkSummaries(runs []benchmarkRun) map[string]benchmarkSummary {
	out := map[string]benchmarkSummary{}
	for _, r := range runs {
		s := out[r.Arm]
		s.Runs++
		s.DurationMS += r.DurationMS
		if r.Status == "completed" {
			s.Completed++
		}
		if r.QualityPass != nil {
			s.QualityChecked++
			if *r.QualityPass {
				s.QualityPassed++
			}
		}
		if r.Job != nil {
			for _, c := range r.Job.ModelCalls {
				s.Calls++
				if !c.UsageKnown {
					s.UnknownUsageCalls++
				}
				if c.CostMicros == nil {
					s.UnknownPriceCalls++
				} else {
					s.KnownCostMicros += *c.CostMicros
				}
				if c.Failed {
					s.FailedCalls++
				}
				if c.RetryReason == "format" {
					s.Retries++
				}
				if c.RetryReason == "archive-fallback" {
					s.Fallbacks++
				}
				if c.RejectedOutput {
					s.RejectedOutputs++
				}
				if c.CacheUsageKnown {
					s.CacheKnownCalls++
					if c.CacheReadTokens > 0 {
						s.CacheHitCalls++
					}
				}
				s.Input += c.InputTokens
				s.Output += c.OutputTokens
				s.CacheRead += c.CacheReadTokens
				s.CacheWrite += c.CacheWriteTokens
			}
		}
		out[r.Arm] = s
	}
	for k, s := range out {
		if s.Calls > 0 {
			v := float64(s.Retries) / float64(s.Calls)
			s.RetryFraction = &v
			if s.UnknownPriceCalls == 0 && s.UnknownUsageCalls == 0 {
				v := s.KnownCostMicros
				s.TotalCostMicros = &v
			}
		}
		if s.CacheKnownCalls > 0 {
			v := float64(s.CacheHitCalls) / float64(s.CacheKnownCalls)
			s.CacheHitFraction = &v
		}
		if s.Input > 0 && s.UnknownUsageCalls == 0 && s.CacheKnownCalls == s.Calls {
			v := float64(s.CacheRead) / float64(s.Input)
			s.CacheReadFraction = &v
		}
		out[k] = s
	}
	return out
}
func validateBenchmark(s benchmarkSpec) error {
	if len(s.Tasks) < 1 || len(s.Tasks) > 20 || len(s.Arms) < 2 || len(s.Arms) > 8 || s.Repetitions < 1 || s.Repetitions > 10 || len(s.Tasks)*len(s.Arms)*s.Repetitions > 100 {
		return errors.New("benchmark requires 1–20 tasks, 2–8 arms, 1–10 repetitions and at most 100 runs")
	}
	if err := s.Budget.validate(); err != nil {
		return err
	}
	if err := s.ExperimentBudget.validate(); err != nil {
		return err
	}
	if s.Budget.MaxTokens <= 0 || s.Budget.MaxCalls <= 0 {
		return errors.New("benchmark requires workflow_budget.max_tokens and max_calls")
	}
	ids := map[string]bool{}
	for _, a := range s.Arms {
		if !validRemoteID(a.ID) || ids[a.ID] || a.ProviderProfile == "" {
			return errors.New("arms require unique safe IDs and a provider_profile")
		}
		ids[a.ID] = true
	}
	ids = map[string]bool{}
	for _, t := range s.Tasks {
		if !validRemoteID(t.ID) || ids[t.ID] || t.Root == "" || len(t.Files) == 0 || t.PromptFile == "" {
			return errors.New("tasks require unique safe IDs, root, files and prompt_file")
		}
		ids[t.ID] = true
		if t.ProjectProfile != "" {
			if _, ok := profileByID(t.ProjectProfile); !ok {
				return fmt.Errorf("unknown project profile %q", t.ProjectProfile)
			}
		}
		if t.ExactOutput && len(t.ExpectedFiles) == 0 {
			return errors.New("exact_output requires expected_files")
		}
		for path := range t.ExpectedFiles {
			if !safeArchivePath(path, false) {
				return errors.New("unsafe expected file path")
			}
		}
		for _, path := range t.ExpectedDeleted {
			if !safeArchivePath(path, false) {
				return errors.New("unsafe expected deletion path")
			}
			if _, ok := t.ExpectedFiles[path]; ok {
				return errors.New("expected file cannot also be deleted")
			}
		}
	}
	return nil
}
func resolveBenchmarkPath(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

type frozenBenchmarkTask struct {
	task                           benchmarkTask
	root, prompt, hash, promptHash string
	files                          []*Node
}

// A browser preview may supply an already frozen task. Its digest and prompt
// are verified again before any provider call; the original workspace is not reread.
type benchmarkApproval struct{ ConfigRevision, Preview, FixtureSHA, PromptSHA string }

func freezeBenchmarkTask(base, dir string, t benchmarkTask, approval ...benchmarkApproval) (frozenBenchmarkTask, error) {
	var f frozenBenchmarkTask
	f.task = t
	var root string
	var files []*Node
	var err error
	if len(approval) == 0 {
		root, err = filepath.EvalSymlinks(resolveBenchmarkPath(base, t.Root))
		if err != nil {
			return f, err
		}
		files, err = selectPaths(root, t.Files, false)
		if err != nil {
			return f, err
		}
	}
	p, err := os.Open(resolveBenchmarkPath(base, t.PromptFile))
	if err != nil {
		return f, err
	}
	defer p.Close()
	prompt, err := readLimited(p, maxInstructionBytes)
	if err != nil || strings.TrimSpace(string(prompt)) == "" {
		return f, errors.New("invalid benchmark prompt")
	}
	f.prompt = string(prompt)
	f.promptHash = fmt.Sprintf("%x", sha256.Sum256(prompt))
	f.root = filepath.Join(dir, "fixtures", t.ID)
	if err = os.MkdirAll(f.root, 0700); err != nil {
		return f, err
	}
	zipPath := filepath.Join(dir, "fixtures", t.ID+".zip")
	if len(approval) == 0 {
		if err = writeZip(root, files, zipPath); err != nil {
			return f, err
		}
	} else {
		if f.promptHash != approval[0].PromptSHA {
			return f, errors.New("approved prompt changed")
		}
		// The snapshot lives in the same private directory as the saved experiment.
		src := filepath.Join(dir, "preview.zip")
		info, e := os.Lstat(src)
		if e != nil || !info.Mode().IsRegular() || info.Size() > 300<<20 {
			return f, errors.New("approved fixture unavailable")
		}
		in, e := openCheckedFile(src, info)
		if e != nil {
			return f, e
		}
		out, e := os.OpenFile(zipPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			in.Close()
			return f, e
		}
		n, e := io.Copy(out, io.LimitReader(in, (300<<20)+1))
		e = errors.Join(e, in.Close(), out.Close())
		if e != nil {
			return f, e
		}
		if n != info.Size() {
			return f, errors.New("approved fixture changed")
		}
		if e = validateZipStrict(zipPath); e != nil {
			return f, e
		}
	}
	f.hash, err = shaFile(zipPath)
	if err != nil {
		return f, err
	}
	if len(approval) > 0 && f.hash != approval[0].FixtureSHA {
		return f, errors.New("approved fixture digest changed")
	}
	entries, err := readArchive(zipPath)
	if err != nil {
		return f, err
	}
	for path, content := range entries {
		dest := filepath.Join(f.root, filepath.FromSlash(path))
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return f, err
		}
		if err = os.WriteFile(dest, content, 0600); err != nil {
			return f, err
		}
		f.files = append(f.files, &Node{name: filepath.Base(path), rel: path})
	}
	profile := t.ProjectProfile
	if profile == "" {
		p, e := readProject(root)
		if e != nil {
			return f, e
		}
		profile = p.Profile
	}
	if err = saveProject(f.root, profile); err != nil {
		return f, err
	}
	if err = os.WriteFile(filepath.Join(dir, "fixtures", t.ID+".prompt.txt"), prompt, 0600); err != nil {
		return f, err
	}
	return f, nil
}
func benchmarkQuality(task benchmarkTask, jobDir string) (*bool, error) {
	if len(task.ExpectedFiles) == 0 && len(task.ExpectedDeleted) == 0 {
		return nil, nil
	}
	actual, err := zipChecksums(filepath.Join(jobDir, "result.zip"))
	if err != nil {
		return nil, err
	}
	expected := map[string]string{}
	for p, c := range task.ExpectedFiles {
		expected[p] = fmt.Sprintf("%x", sha256.Sum256([]byte(c)))
	}
	pass := true
	if task.ExactOutput {
		pass = maps.Equal(expected, actual)
	} else {
		for p, h := range expected {
			if actual[p] != h {
				pass = false
			}
		}
	}
	for _, p := range task.ExpectedDeleted {
		if _, ok := actual[p]; ok {
			pass = false
		}
	}
	return &pass, nil
}
func tightLimit64(a, b int64) int64 {
	if a == 0 || b > 0 && b < a {
		return b
	}
	return a
}
func tightLimit(a, b int) int {
	if a == 0 || b > 0 && b < a {
		return b
	}
	return a
}
func combineBudgets(a, b WorkflowBudget) WorkflowBudget {
	return WorkflowBudget{MaxTokens: tightLimit64(a.MaxTokens, b.MaxTokens), MaxCostMicros: tightLimit64(a.MaxCostMicros, b.MaxCostMicros), MaxCalls: tightLimit(a.MaxCalls, b.MaxCalls)}
}
func runBenchmark(args []string, w io.Writer) error {
	return runBenchmarkContext(context.Background(), args, w, "")
}

// Web runs reuse the CLI execution engine with a private, preallocated directory.
func runBenchmarkContext(ctx context.Context, args []string, w io.Writer, outputDir string, approval ...benchmarkApproval) error {
	flags := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	flags.SetOutput(w)
	specFile := flags.String("spec", "", "benchmark JSON file")
	reportFile := flags.String("report", "", "display a saved benchmark report without inference")
	confirm := flags.Bool("confirm-send", false, "allow sending selected fixture data to all configured arms")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *reportFile != "" {
		if *specFile != "" || *confirm || flags.NArg() != 0 {
			return errors.New("--report cannot be combined with execution flags")
		}
		f, e := os.Open(*reportFile)
		if e != nil {
			return e
		}
		defer f.Close()
		var report benchmarkReport
		if e = decodeBoundedJSON(f, &report, 64<<20); e != nil {
			return e
		}
		if report.Version != 1 {
			return errors.New("unsupported benchmark report version")
		}
		return printBenchmarkReport(w, report)
	}
	if *specFile == "" || flags.NArg() != 0 {
		return errors.New("usage: pipkin benchmark --spec experiment.json [--confirm-send] | --report report.json")
	}
	specPath, err := filepath.Abs(*specFile)
	if err != nil {
		return err
	}
	file, err := os.Open(specPath)
	if err != nil {
		return err
	}
	defer file.Close()
	raw, err := readLimited(file, 1<<20)
	if err != nil {
		return err
	}
	var spec benchmarkSpec
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&spec); err != nil {
		return err
	}
	if !json.Valid(raw) {
		return errors.New("invalid benchmark JSON")
	}
	if err = validateBenchmark(spec); err != nil {
		return err
	}
	configData, err := readProfileConfig(configPath())
	if err != nil {
		return err
	}
	configHash := profileRevision(configData)
	if len(approval) > 0 && approval[0].ConfigRevision != configHash {
		return errors.New("provider settings changed since preview; create a new preview")
	}
	// All provider routes and agent names are validated before taking a billable action.
	configs := map[string]Config{}
	// Pin a single pricing snapshot for all arms, rather than reloading it between profiles.
	var sharedCatalog *modelCatalog
	if os.Getenv("PIPKIN_TRUST_CATALOG_PRICES") == "1" {
		if c, e := readCatalog(catalogPath()); e == nil && catalogFresh(c) {
			sharedCatalog = &c
		}
	}
	for _, arm := range spec.Arms {
		cfg := loadProviderConfig(arm.ProviderProfile)
		cfg.catalog = sharedCatalog
		if cfg.configError != nil {
			return cfg.configError
		}
		if !cfg.supportsAgentic() {
			return errors.New("benchmark requires text-capable provider profiles")
		}
		cfg.WorkflowBudget = combineBudgets(combineBudgets(cfg.WorkflowBudget, spec.Budget), spec.ExperimentBudget)
		cfg.explicitStageModel = true
		cfg.explicitAgentProfile = arm.AgentProfile
		if cfg.explicitAgentProfile == "" {
			cfg.explicitAgentProfile = "builtin"
		}
		if cfg.explicitAgentProfile != "project" {
			p, e := cfg.agentProfileByName(cfg.explicitAgentProfile)
			if e != nil {
				return e
			}
			for _, stage := range deliveryStages(cfg.explicitAgentProfile, p) {
				if _, e = stageConfig(cfg, p, stage); e != nil {
					return e
				}
			}
		}
		configs[arm.ID] = cfg
	}
	var plan bytes.Buffer
	fmt.Fprintf(&plan, "%d tasks × %d arms × %d trials = %d workflows; seed %d\n", len(spec.Tasks), len(spec.Arms), spec.Repetitions, len(spec.Tasks)*len(spec.Arms)*spec.Repetitions, spec.Seed)
	fmt.Fprintf(&plan, "Per workflow limits: %d tokens, %d calls, $%.6f (zero = unlimited)\n", spec.Budget.MaxTokens, spec.Budget.MaxCalls, float64(spec.Budget.MaxCostMicros)/1e6)
	fmt.Fprintf(&plan, "Experiment limits: %d tokens, %d calls, $%.6f (zero = unlimited)\n", spec.ExperimentBudget.MaxTokens, spec.ExperimentBudget.MaxCalls, float64(spec.ExperimentBudget.MaxCostMicros)/1e6)
	var preflight []error
	describe := func(stage string, c Config) {
		fmt.Fprintf(&plan, "    %s: %s / %s · %s", stage, c.Provider, c.Model, c.BaseURL)
		if c.APIKeyEnv != "" && os.Getenv(c.APIKeyEnv) == "" {
			e := fmt.Errorf("missing %s for %s", c.APIKeyEnv, stage)
			preflight = append(preflight, e)
			fmt.Fprintf(&plan, " · %s", e)
		}
		if rates, ok := ratesFor(c); ok {
			fmt.Fprintf(&plan, " · rates $%g / $%g / $%g / $%g per M (input/output/cache read/write)", rates.Input, rates.Output, rates.CacheRead, rates.CacheWrite)
		} else {
			fmt.Fprint(&plan, " · price unknown")
			if c.WorkflowBudget.MaxCostMicros > 0 {
				preflight = append(preflight, fmt.Errorf("missing token prices for %s/%s", c.Provider, c.Model))
			}
		}
		fmt.Fprintln(&plan)
	}
	for _, arm := range spec.Arms {
		cfg := configs[arm.ID]
		fmt.Fprintf(&plan, "  %s: %s / %s · agent %s\n", arm.ID, cfg.Provider, cfg.Model, cfg.explicitAgentProfile)
		fmt.Fprintf(&plan, "    effective caps: %d tokens / %d calls / $%.6f\n", cfg.WorkflowBudget.MaxTokens, cfg.WorkflowBudget.MaxCalls, float64(cfg.WorkflowBudget.MaxCostMicros)/1e6)
		for _, task := range spec.Tasks {
			if !task.Agentic {
				describe(task.ID+" / delivery", cfg)
				continue
			}
			name := cfg.explicitAgentProfile
			if name == "project" {
				id := task.ProjectProfile
				if id == "" {
					project, e := readProject(resolveBenchmarkPath(filepath.Dir(specPath), task.Root))
					if e != nil {
						return e
					}
					id = project.Profile
				}
				name = "project:" + id
			}
			p, e := cfg.agentProfileByName(name)
			if e != nil {
				return e
			}
			if e = validateStageRoutes(cfg, name, p); e != nil {
				preflight = append(preflight, e)
			}
			for _, stage := range deliveryStages(name, p) {
				if stage.Kind == "validate" {
					continue
				}
				route, e := stageConfig(cfg, p, stage)
				if e != nil {
					return e
				}
				describe(task.ID+" / "+stage.Name, route)
			}
		}
	}
	for _, e := range preflight {
		fmt.Fprintln(&plan, "Preflight warning:", e)
	}
	const dryNotice = "Dry run: no source files sent. Use --confirm-send to execute.\n"
	latest, e := readProfileConfig(configPath())
	if e != nil {
		return e
	}
	if profileRevision(latest) != configHash {
		return errors.New("provider settings changed while preparing the experiment")
	}
	if !*confirm {
		fmt.Fprint(w, plan.String(), dryNotice)
		return nil
	}
	if len(approval) > 0 && approval[0].Preview != plan.String()+dryNotice {
		return errors.New("model routes or prices changed since preview; create a new preview")
	}
	if len(preflight) > 0 {
		return fmt.Errorf("experiment preflight: %w", errors.Join(preflight...))
	}
	fmt.Fprint(w, plan.String())
	dir := outputDir
	if dir == "" {
		parent := filepath.Join(outputDirectory(), "benchmarks")
		if err = os.MkdirAll(parent, 0700); err != nil {
			return err
		}
		dir, err = os.MkdirTemp(parent, "experiment-")
		if err != nil {
			return err
		}
	}
	report := benchmarkReport{Version: 1, Created: time.Now().UTC().Format(time.RFC3339Nano), Spec: spec, ConfigSHA256: configHash, Status: "running"}
	// Expected content is private fixture data. It is stored only in this private report; never sent as a model prompt.
	reportPath := filepath.Join(dir, "report.json")
	save := func() error {
		report.Arms = benchmarkSummaries(report.Runs)
		b, e := json.MarshalIndent(report, "", "  ")
		if e != nil {
			return e
		}
		return atomicFile(reportPath, b, 0600)
	}
	if err = save(); err != nil {
		return err
	}
	fmt.Fprintln(w, "Report:", reportPath)
	stop := func(reason string) error {
		report.Status = "stopped"
		report.StopReason = reason
		if e := save(); e != nil {
			return e
		}
		return errors.New(reason)
	}
	frozen := make([]frozenBenchmarkTask, 0, len(spec.Tasks))
	for _, t := range spec.Tasks {
		f, e := freezeBenchmarkTask(filepath.Dir(specPath), dir, t, approval...)
		if e != nil {
			return stop(e.Error())
		}
		frozen = append(frozen, f)
	}
	for _, task := range frozen {
		for _, arm := range spec.Arms {
			cfg := configs[arm.ID]
			if task.task.Agentic {
				name, p, e := cfg.deliveryAgentProfile(task.root)
				if e != nil {
					return stop(e.Error())
				}
				if e = validateStageRoutes(cfg, name, p); e != nil {
					return stop(e.Error())
				}
			} else {
				if cfg.APIKeyEnv != "" && os.Getenv(cfg.APIKeyEnv) == "" {
					return stop("missing " + cfg.APIKeyEnv)
				}
				if cfg.WorkflowBudget.MaxCostMicros > 0 || spec.ExperimentBudget.MaxCostMicros > 0 {
					if _, ok := ratesFor(cfg); !ok {
						return stop("missing token prices for " + cfg.Provider + "/" + cfg.Model)
					}
				}
			}
		}
	}
	rng := rand.New(rand.NewSource(spec.Seed))
	remaining := spec.ExperimentBudget
	for trial := 1; trial <= spec.Repetitions; trial++ {
		for _, task := range frozen {
			for _, idx := range rng.Perm(len(spec.Arms)) {
				if err := ctx.Err(); err != nil {
					return stop(err.Error())
				}
				arm := spec.Arms[idx]
				cfg := configs[arm.ID]
				cfg.WorkflowBudget = combineBudgets(cfg.WorkflowBudget, remaining)
				run := benchmarkRun{Task: task.task.ID, Arm: arm.ID, Trial: trial, InputSHA256: task.hash, PromptSHA256: task.promptHash, Status: "running"}
				start := time.Now()
				child := withWorkflowEvents(ctx, func(e workflowEvent) {
					if e.Type == "job" {
						run.JobDir = e.Job
					}
				})
				e := workflowSendConfigured(child, task.root, task.files, task.prompt, task.task.Agentic, cfg)
				run.DurationMS = time.Since(start).Milliseconds()
				if e != nil {
					run.Status = "failed"
					run.Error = e.Error()
				} else {
					run.Status = "completed"
				}
				if run.JobDir != "" {
					data, e := os.ReadFile(filepath.Join(run.JobDir, "job.json"))
					if e != nil {
						return stop(e.Error())
					}
					var job WorkflowJob
					if e = json.Unmarshal(data, &job); e != nil {
						return stop(e.Error())
					}
					run.Job = &job
					if job.InputSHA256 != task.hash {
						run.Status = "failed"
						run.Error = "input snapshot hash differs"
					}
					if run.Status == "completed" {
						run.QualityPass, e = benchmarkQuality(task.task, run.JobDir)
						if e != nil {
							run.Status = "failed"
							run.Error = e.Error()
						}
					}
				}
				if run.Status != "completed" && (len(task.task.ExpectedFiles) > 0 || len(task.task.ExpectedDeleted) > 0) {
					pass := false
					run.QualityPass = &pass
				}
				report.Runs = append(report.Runs, run)
				if err = save(); err != nil {
					return err
				}
				fmt.Fprintf(w, "%s / %s / trial %d: %s\n", run.Task, run.Arm, trial, run.Status)
				if err := ctx.Err(); err != nil {
					return stop(err.Error())
				}
				if run.Job == nil {
					return stop("workflow failed before durable job creation")
				}
				j := run.Job
				used, cost := j.budgetTotals()
				if j.Budget != nil {
					used += j.Budget.ReservedTokens
					cost += j.Budget.ReservedCostMicros
				}
				calls := len(j.ModelCalls)
				if spec.ExperimentBudget.MaxTokens > 0 {
					remaining.MaxTokens -= used
					if remaining.MaxTokens < 0 || (remaining.MaxTokens == 0 && len(report.Runs) < len(spec.Tasks)*len(spec.Arms)*spec.Repetitions) {
						return stop("experiment token allowance exhausted")
					}
				}
				if spec.ExperimentBudget.MaxCostMicros > 0 {
					remaining.MaxCostMicros -= cost
					if remaining.MaxCostMicros < 0 || (remaining.MaxCostMicros == 0 && len(report.Runs) < len(spec.Tasks)*len(spec.Arms)*spec.Repetitions) {
						return stop("experiment monetary allowance exhausted")
					}
				}
				if spec.ExperimentBudget.MaxCalls > 0 {
					remaining.MaxCalls -= calls
					if remaining.MaxCalls < 0 || (remaining.MaxCalls == 0 && len(report.Runs) < len(spec.Tasks)*len(spec.Arms)*spec.Repetitions) {
						return stop("experiment call allowance exhausted")
					}
				}
				if j.Budget != nil && strings.Contains(j.Budget.StopReason, "exceeded reservation") {
					return stop(j.Budget.StopReason)
				}
				if j.Budget != nil && j.Budget.ReservedTokens > 0 {
					return stop("unreconciled provider usage; investigate before further runs")
				}
			}
		}
	}
	report.Status = "completed"
	if err := save(); err != nil {
		return err
	}
	return printBenchmarkReport(w, report)
}

// Summary is recomputed from the per-call ledger rather than trusting cached totals.
func printBenchmarkReport(w io.Writer, report benchmarkReport) error {
	fmt.Fprintf(w, "Experiment: %s · %s · seed %d\n", report.Status, report.Created, report.Spec.Seed)
	if report.StopReason != "" {
		fmt.Fprintln(w, "Stopped:", safeDisplayLine(report.StopReason))
	}
	arms := benchmarkSummaries(report.Runs)
	names := make([]string, 0, len(arms))
	for name := range arms {
		names = append(names, name)
	}
	sort.Strings(names)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ARM\tCOMPLETED\tQUALITY\tTOKENS IN/OUT\tCACHE HIT\tRETRIES\tEST. USD\tTIME (s)")
	for _, name := range names {
		s := arms[name]
		quality := "not checked"
		if s.QualityChecked > 0 {
			quality = fmt.Sprintf("%d/%d", s.QualityPassed, s.QualityChecked)
		}
		cache := "unknown"
		if s.CacheHitFraction != nil {
			cache = fmt.Sprintf("%.1f%% (%d/%d known)", 100*(*s.CacheHitFraction), s.CacheKnownCalls, s.Calls)
		}
		cost := "unknown"
		if s.TotalCostMicros != nil {
			cost = fmt.Sprintf("%.6f", float64(*s.TotalCostMicros)/1e6)
		}
		fmt.Fprintf(tw, "%s\t%d/%d\t%s\t%d/%d\t%s\t%d\t%s\t%.2f\n", safeDisplayLine(name), s.Completed, s.Runs, quality, s.Input, s.Output, cache, s.Retries, cost, float64(s.DurationMS)/1000)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "Token counts include reported usage only. Estimated costs are not invoices. Compare quality and usage completeness before selecting a model.")
	return nil
}
