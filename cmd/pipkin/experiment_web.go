package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

const experimentRecordLimit = 64 << 20

type webExperimentRecord struct {
	ID, Created, Status, Error, ConfigRevision, Preview string
	Spec                                                benchmarkSpec
	FixtureSHA, PromptSHA                               string
}
type webExperimentArm struct {
	ID      string
	Summary benchmarkSummary
}
type webExperimentView struct {
	Records    []webExperimentRecord
	Record     *webExperimentRecord
	Report     *benchmarkReport
	Arms       []webExperimentArm
	AgentNames []string
	CanCancel  bool
	Live       bool
}
type webExperimentState struct {
	mu     sync.Mutex
	active string
	cancel context.CancelFunc
}

func experimentBase(root string) string {
	return filepath.Join(outputDirectory(), "web-experiments", consoleWorkspaceKey(root))
}
func experimentDir(root, id string) (string, error) {
	if !validRemoteID(id) || !strings.HasPrefix(id, "experiment-") {
		return "", errors.New("invalid experiment ID")
	}
	base := experimentBase(root)
	dir := filepath.Join(base, id)
	for _, p := range []string{filepath.Dir(base), base, dir} {
		info, e := os.Lstat(p)
		if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("experiment not found")
		}
	}
	return dir, nil
}
func writeExperimentRecord(dir string, record webExperimentRecord) error {
	b, e := json.MarshalIndent(record, "", "  ")
	if e != nil {
		return e
	}
	return atomicFile(filepath.Join(dir, "experiment.json"), b, 0600)
}
func loadExperimentRecord(root, id string) (string, webExperimentRecord, error) {
	var rec webExperimentRecord
	dir, e := experimentDir(root, id)
	if e != nil {
		return "", rec, e
	}
	e = readConsoleJSON(filepath.Join(dir, "experiment.json"), &rec, 2<<20)
	if e != nil || rec.ID != id {
		return "", rec, errors.New("experiment not found")
	}
	for _, t := range rec.Spec.Tasks {
		if t.Root != root {
			return "", rec, errors.New("experiment belongs to another workspace")
		}
	}
	return dir, rec, nil
}
func listExperiments(root string) []webExperimentRecord {
	entries, _ := os.ReadDir(experimentBase(root))
	var out []webExperimentRecord
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "experiment-") {
			continue
		}
		_, r, e := loadExperimentRecord(root, entry.Name())
		if e == nil {
			r.Spec = benchmarkSpec{}
			r.Preview = ""
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
	return out[:min(100, len(out))]
}
func createExperimentDraft(root string, r *http.Request) (string, error) {
	cfg := loadConfig()
	if cfg.configError != nil {
		return "", cfg.configError
	}
	prompt := strings.TrimSpace(r.PostForm.Get("prompt"))
	if prompt == "" || len(prompt) > maxInstructionBytes {
		return "", errors.New("provide a task prompt of at most 32 KiB")
	}
	paths := r.PostForm["files"]
	if len(paths) == 0 || len(paths) > 20000 {
		return "", errors.New("select at least one fixture file")
	}
	for _, p := range paths {
		if !safeArchivePath(p, false) || filepath.Clean(p) != p || !hiddenPathAllowed(p, false) {
			return "", errors.New("unsafe or hidden fixture path")
		}
		info, e := statSelectedPath(root, p)
		if e != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("fixture is not a regular file: %s", p)
		}
	}
	files, e := selectPaths(root, paths, false)
	if e != nil {
		return "", e
	}
	paths = nil
	for _, f := range files {
		paths = append(paths, f.rel)
	}
	budget, e := formBudget(r, "workflow_")
	if e != nil {
		return "", e
	}
	total, e := formBudget(r, "experiment_")
	if e != nil {
		return "", e
	}
	if total.MaxTokens <= 0 || total.MaxCalls <= 0 {
		return "", errors.New("experiment requires a total token and call ceiling")
	}
	repeat, e := formLimit(r, "repetitions", 10)
	if e != nil {
		return "", e
	}
	seed, e := strconv.ParseInt(r.PostForm.Get("seed"), 10, 64)
	if e != nil {
		return "", errors.New("invalid randomisation seed")
	}
	spec := benchmarkSpec{Seed: seed, Repetitions: int(repeat), Budget: budget, ExperimentBudget: total}
	project, e := readProject(root)
	if e != nil {
		return "", e
	}
	t := benchmarkTask{ID: "task", Root: root, Files: paths, PromptFile: "prompt.txt", ProjectProfile: project.Profile, Agentic: r.PostForm.Get("agentic") == "1"}
	if raw := strings.TrimSpace(r.PostForm.Get("expected_files")); raw != "" {
		if e = json.Unmarshal([]byte(raw), &t.ExpectedFiles); e != nil {
			return "", errors.New("expected files must be a JSON object mapping relative paths to exact content")
		}
	}
	for _, p := range strings.Split(r.PostForm.Get("expected_deleted"), "\n") {
		if p = strings.TrimSpace(p); p != "" {
			t.ExpectedDeleted = append(t.ExpectedDeleted, p)
		}
	}
	t.ExactOutput = r.PostForm.Get("exact_output") == "1"
	spec.Tasks = []benchmarkTask{t}
	for i := 1; i <= 4; i++ {
		n := strconv.Itoa(i)
		profile := r.PostForm.Get("profile_" + n)
		if profile == "" {
			continue
		}
		if _, ok := cfg.ProviderProfiles[profile]; !ok {
			return "", errors.New("choose a named provider profile")
		}
		a := benchmarkArm{ID: "arm-" + n, ProviderProfile: profile}
		if t.Agentic {
			a.AgentProfile = r.PostForm.Get("agent_" + n)
			if a.AgentProfile == "" {
				a.AgentProfile = "builtin"
			}
			if a.AgentProfile != "project" {
				if _, e := consoleAgentProfile(cfg, a.AgentProfile); e != nil {
					return "", e
				}
			}
		}
		spec.Arms = append(spec.Arms, a)
	}
	if e = validateBenchmark(spec); e != nil {
		return "", e
	}
	base := experimentBase(root)
	if e = os.MkdirAll(base, 0700); e != nil {
		return "", e
	}
	for _, p := range []string{filepath.Dir(base), base} {
		info, e := os.Lstat(p)
		if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("unsafe experiment storage")
		}
	}
	dir, e := os.MkdirTemp(base, "experiment-")
	if e != nil {
		return "", e
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	raw, e := json.MarshalIndent(spec, "", "  ")
	if e != nil {
		return "", e
	}
	if e = atomicFile(filepath.Join(dir, "spec.json"), raw, 0600); e != nil {
		return "", e
	}
	if e = atomicFile(filepath.Join(dir, "prompt.txt"), []byte(prompt), 0600); e != nil {
		return "", e
	}
	if e = writeZip(root, files, filepath.Join(dir, "preview.zip")); e != nil {
		return "", e
	}
	digest, e := shaFile(filepath.Join(dir, "preview.zip"))
	if e != nil {
		return "", e
	}
	config, e := readProfileConfig(configPath())
	if e != nil {
		return "", e
	}
	var preview bytes.Buffer
	if e = runBenchmarkContext(r.Context(), []string{"--spec", filepath.Join(dir, "spec.json")}, &preview, ""); e != nil {
		return "", e
	}
	rec := webExperimentRecord{ID: filepath.Base(dir), Created: time.Now().UTC().Format(time.RFC3339Nano), Status: "draft", Spec: spec, ConfigRevision: profileRevision(config), Preview: preview.String(), FixtureSHA: digest, PromptSHA: fmt.Sprintf("%x", sha256.Sum256([]byte(prompt)))}
	if e = writeExperimentRecord(dir, rec); e != nil {
		return "", e
	}
	keep = true
	return rec.ID, nil
}
func (s *webExperimentState) launch(root, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != "" {
		return errors.New("another experiment is running in this browser server")
	}
	dir, rec, e := loadExperimentRecord(root, id)
	if e != nil {
		return e
	}
	e = withFileLock(filepath.Join(dir, "lock"), func() error {
		_, current, e := loadExperimentRecord(root, id)
		if e != nil {
			return e
		}
		if current.Status != "draft" {
			return errors.New("only an unstarted preview can be launched")
		}
		rec = current
		raw, e := readProfileConfig(configPath())
		if e != nil {
			return e
		}
		if profileRevision(raw) != rec.ConfigRevision {
			return errors.New("provider settings changed since preview; create a new preview")
		}
		// Restore the exact preview specification; never trust submitted paths or a second specification.
		b, e := json.MarshalIndent(rec.Spec, "", "  ")
		if e != nil {
			return e
		}
		if e = atomicFile(filepath.Join(dir, "spec.json"), b, 0600); e != nil {
			return e
		}
		rec.Status = "running"
		return writeExperimentRecord(dir, rec)
	})
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	s.active = id
	s.cancel = cancel
	go func() {
		defer cancel()
		defer func() { s.mu.Lock(); s.active = ""; s.cancel = nil; s.mu.Unlock() }()
		e := runBenchmarkContext(ctx, []string{"--spec", filepath.Join(dir, "spec.json"), "--confirm-send"}, io.Discard, dir, benchmarkApproval{rec.ConfigRevision, rec.Preview, rec.FixtureSHA, rec.PromptSHA})
		rec.Status = "completed"
		if e != nil {
			rec.Status = "stopped"
			rec.Error = e.Error()
		}
		if ctx.Err() != nil && e != nil {
			rec.Status = "cancelled"
			rec.Error = ctx.Err().Error() + ": " + e.Error()
		}
		if e := writeExperimentRecord(dir, rec); e != nil {
			fmt.Fprintln(os.Stderr, "experiment status:", e)
		}
	}()
	return nil
}
func (s *webExperimentState) isActive(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active == id && id != ""
}
func (s *webExperimentState) stop(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != id || s.cancel == nil {
		return errors.New("experiment is not running in this server")
	}
	s.cancel()
	return nil
}
func (s *webExperimentState) handler(root string, render func(http.ResponseWriter, webPage), protected func(http.ResponseWriter, *http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v := &webExperimentView{}
		page := webPage{Title: "Experiments", Root: root, Experiments: v}
		id := r.URL.Query().Get("id")
		if r.Method != http.MethodGet {
			if !protected(w, r) {
				return
			}
			id = r.PostForm.Get("id")
			var e error
			switch r.PostForm.Get("action") {
			case "preview":
				id, e = createExperimentDraft(root, r)
			case "launch":
				if r.PostForm.Get("confirm") != "1" {
					e = errors.New("confirm the external data transfer before launching")
				} else {
					e = s.launch(root, id)
				}
			case "cancel":
				e = s.stop(id)
			case "discard":
				var dir string
				var rec webExperimentRecord
				dir, rec, e = loadExperimentRecord(root, id)
				if e == nil {
					e = withFileLock(filepath.Join(dir, "lock"), func() error {
						_, rec, e = loadExperimentRecord(root, id)
						if e != nil {
							return e
						}
						if rec.Status != "draft" {
							return errors.New("only unstarted previews can be discarded")
						}
						return os.RemoveAll(dir)
					})
				}
				if e == nil {
					id = ""
				}
			default:
				e = errors.New("unknown experiment action")
			}
			if e == nil {
				target := "/experiments"
				if id != "" {
					target += "?id=" + id
				}
				http.Redirect(w, r, target, 303)
				return
			}
			page.Error = e.Error()
			page.HTTPStatus = 422
		}
		v.Records = listExperiments(root)
		v.AgentNames = consoleAgentNames(loadConfig())
		if id != "" {
			dir, rec, e := loadExperimentRecord(root, id)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			v.Record = &rec
			v.Live = s.isActive(id)
			v.CanCancel = v.Live && rec.Status == "running"
			var report benchmarkReport
			if e = readConsoleJSON(filepath.Join(dir, "report.json"), &report, experimentRecordLimit); e == nil && report.Version == 1 {
				report.Arms = benchmarkSummaries(report.Runs)
				v.Report = &report
				for _, a := range rec.Spec.Arms {
					v.Arms = append(v.Arms, webExperimentArm{a.ID, report.Arms[a.ID]})
				}
			} else if e != nil && !os.IsNotExist(e) {
				page.Error = "Report unavailable: " + e.Error()
			}
			if r.URL.Query().Get("download") == "report" {
				if v.Report == nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Disposition", `attachment; filename="`+id+`-report.json"`)
				w.Header().Set("Cache-Control", "no-store")
				_ = json.NewEncoder(w).Encode(v.Report)
				return
			}
		} else {
			page.Dirs, _ = buildWebDirTree("", root, false)
		}
		render(w, page)
	}
}
