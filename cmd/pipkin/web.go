package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

type webSession struct{ ID, Project, Status, Model, Created string }
type webProvider struct {
	Name, Label string
	Agentic     bool
}
type webLine struct {
	Text string
	Kind string
}
type webFile struct {
	Anchor                                  string
	Path, Status, WorkspaceStatus, Decision string
	Applied                                 bool
	Diff                                    []webLine
}
type webDir struct {
	Name, Rel              string
	Dir, Ignored, Selected bool
	Spreadsheet            bool
	Children               []webDir
}
type webGitHistory struct {
	Scope, Label, Upstream, DiffTitle string
	Local                             bool
	Commits                           []gitCommit
	Patch                             []webLine
}

type webPage struct {
	WorkspaceImport                                              bool
	WorkspaceProjects                                            []string
	ZDR                                                          bool
	Overview                                                     *consoleOverview
	ConsoleSettings                                              *consoleSettings
	Experiments                                                  *webExperimentView
	ActiveSection                                                string
	EffectiveBudget                                              WorkflowBudget
	ConfigIssue                                                  string
	Workbook                                                     bool
	WorkbookPaths                                                []string
	WorkbookSheets                                               []workbookPreviewSheet
	WorkbookInput, WorkbookOutput, WorkbookEdits, WorkbookResult string
	Project                                                      *projectInfo
	ProjectProfiles                                              []projectProfile

	ProjectGuidance, ProjectGuidanceSource string
	Conversations                          []conversationSummary
	Conversation                           conversation

	FreePrompt                                   bool
	Profiles                                     bool
	Catalog                                      *catalogWebView
	ProfileDraft, ProfileRevision                string
	ContextSelected                              bool
	PromptSystem                                 string
	SkillPaths                                   []string
	BundledSkills                                []bundledSkillView
	InstructionPath, InstructionDraft            string
	HTTPStatus                                   int
	Help                                         bool
	About                                        *buildInfo
	Instructions                                 *instructionSettings
	InstructionFiles                             string
	Git                                          *webGitHistory
	ShowHidden                                   bool
	Title, Mode, Job, Error, Notice, Root, Token string
	Sessions                                     []webSession
	Files                                        []webFile
	Dirs                                         []webDir
	JobInfo                                      WorkflowJob
	Prompt                                       string
	Links                                        []serviceLink
	AgenticAvailable                             bool
	AgenticSelected                              bool
	DraftProvider                                string
	AgentProfile                                 string
	AgentStages                                  []deliveryStage
	AgentRunner                                  string
	Approved, Rejected, Pending, Applied         int
	ReadyToCopy                                  int
	ReviewRevision                               uint64
	Provider, Model, ActiveProvider, Stage       string
	Providers                                    []webProvider
	Progress                                     workflowEvent
}

var reviewHTML = template.Must(template.New("web.html").Funcs(template.FuncMap{"skillActive": slices.Contains[[]string, string], "freePromptSources": freePromptSources, "usd": displayUSD, "optionalUSD": displayOptionalUSD, "percent": displayPercent, "count": displayCount, "duration": displayDuration, "usdNumber": func(v int64) float64 { return float64(v) / 1e6 }, "priceFields": func() []string { return []string{"input", "output", "cache_read", "cache_write"} }, "experimentArmNumbers": func() []int { return []int{1, 2, 3, 4} }, "derefBool": func(v *bool) bool { return v != nil && *v }, "runtimeProviders": func() []string {
	return []string{"openai", "anthropic", "xai", "digitalocean", "vllm", "strata", "openai-archive"}
}}).ParseFS(webTemplateFiles, "web.html", "help.html", "console.html"))

type serviceLink struct {
	Label string
	URL   string
}

func configuredLinks(cfg Config) []serviceLink {
	var links []serviceLink
	if raw := strings.TrimSpace(os.Getenv("LISTEN_URL")); raw != "" {
		if addr, err := parseListen(raw); err == nil {
			links = append(links, serviceLink{"Web UI", "http://" + addr})
		}
	}
	raw := langfuseURL(cfg)
	if display := strings.TrimSpace(os.Getenv("PIPKIN_LANGFUSE_DISPLAY_URL")); display != "" && raw != "" {
		raw = display
	}
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" && u.User == nil &&
		(u.Scheme == "http" || u.Scheme == "https") && strings.IndexFunc(raw, unicode.IsControl) == -1 {
		links = append(links, serviceLink{"Langfuse", u.String()})
	}
	return links
}

func serveWebFromEnv(root string) error {
	raw := strings.TrimSpace(os.Getenv("LISTEN_URL"))
	if raw == "" {
		return errors.New("set LISTEN_URL=http://127.0.0.1:8787 to enable the web UI")
	}
	return serveWeb(raw, root)
}
func parseListen(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("LISTEN_URL must be an http://loopback-host:port URL")
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return "", err
	}
	ip := net.ParseIP(host)
	if !(strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()) {
		return "", errors.New("web UI has no remote authentication; bind only to loopback")
	}
	if port == "" {
		return "", errors.New("LISTEN_URL requires port")
	}
	return u.Host, nil
}
func listWebSessions(root string) []webSession {
	base := filepath.Join(outputDirectory(), "jobs")
	projects, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var sessions []webSession
	for _, proj := range projects {
		if proj.Name() != filepath.Base(root) || !proj.IsDir() || proj.Type()&os.ModeSymlink != 0 {
			continue
		}
		jobs, err := os.ReadDir(filepath.Join(base, proj.Name()))
		if err != nil {
			continue
		}
		for _, job := range jobs {
			if !job.IsDir() || job.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(job.Name(), "job-") {
				continue
			}
			var info WorkflowJob
			if readConsoleJSON(filepath.Join(base, proj.Name(), job.Name(), "job.json"), &info, 8<<20) != nil || info.Root != root {
				continue
			}
			sessions = append(sessions, webSession{ID: job.Name(), Project: proj.Name(), Status: info.Status, Model: info.Model, Created: info.Created})
		}
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Created > sessions[j].Created })
	return sessions
}
func webDiff(f ReviewFile, mode string) []webLine {
	before := f.Before
	if mode == "current" {
		before = f.Current
	}
	for _, path := range []string{before, f.After} {
		if info, err := os.Stat(path); err == nil && info.Size() > 256*1024 {
			return []webLine{{Text: "File too large for browser preview."}}
		}
	}
	return formatWebDiff(diffLines(f, mode), true)
}

func formatWebDiff(lines []string, stripHeaders bool) []webLine {
	var output []webLine
	inHunk := false
	for _, line := range lines {
		kind := ""
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case !inHunk && (strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "index ")):
			// The delivery review heading already identifies the path.
			if stripHeaders {
				continue
			}
		case strings.HasPrefix(line, "+"):
			kind = "added"
		case strings.HasPrefix(line, "-"):
			kind = "removed"
		case strings.HasPrefix(line, "@@"):
			inHunk = true
			kind = "hunk"
		}
		output = append(output, webLine{Text: line, Kind: kind})
	}
	return output
}

func buildWebDirTree(root, base string, showHidden ...bool) ([]webDir, error) {
	tree := &Node{rel: root, selected: true, includeHidden: len(showHidden) > 0 && showHidden[0]}
	if err := scan(tree, base); err != nil {
		return nil, err
	}
	var convert func(*Node) []webDir
	convert = func(parent *Node) []webDir {
		dirs := make([]webDir, 0, len(parent.children))
		for _, node := range parent.children {
			dirs = append(dirs, webDir{
				Name: node.name, Rel: filepath.ToSlash(node.rel), Dir: node.dir,
				Ignored: node.ignored, Selected: node.selected, Children: convert(node), Spreadsheet: !node.dir && spreadsheetPath(node.rel) && hiddenPathAllowed(node.rel, false),
			})
		}
		return dirs
	}
	return convert(tree), nil
}
func selectWebDraft(dirs []webDir, files map[string]string) {
	for i := range dirs {
		_, dirs[i].Selected = files[dirs[i].Rel]
		selectWebDraft(dirs[i].Children, files)
	}
}

func webJobDir(rel string) (string, error) {
	parts := strings.Split(rel, "/")
	if len(parts) != 2 || parts[0] == "" || !strings.HasPrefix(parts[1], "job-") {
		return "", errors.New("invalid job")
	}
	for _, p := range parts {
		if p == "." || p == ".." || filepath.Base(p) != p || strings.Contains(p, "\\") {
			return "", errors.New("invalid job")
		}
	}
	base := filepath.Join(outputDirectory(), "jobs")
	dir := filepath.Join(base, parts[0], parts[1])
	for _, p := range []string{filepath.Join(base, parts[0]), dir} {
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("unknown job")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "job.json")); err != nil {
		return "", errors.New("unknown job")
	}
	return dir, nil
}
func webHandler() http.Handler { cwd, _ := os.Getwd(); return webHandlerForRoot(cwd) }
func webHandlerForRoot(root string) http.Handler {
	root, _ = filepath.Abs(root)
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		panic(err)
	}
	token := hex.EncodeToString(tokenBytes)
	mux := http.NewServeMux()
	type deliveryProgress struct {
		stage string
		usage workflowEvent
	}
	var live sync.Map // key is the absolute delivery directory
	// Serialize review snapshots and decision changes within this server.
	var reviewMu sync.Mutex
	var workspaceMu sync.Mutex
	scopedJob := func(rel string) (string, error) {
		dir, err := webJobDir(rel)
		if err != nil {
			return "", err
		}
		if !strictSessionJob(dir) {
			return "", retentionBlocked()
		}
		b, err := os.ReadFile(filepath.Join(dir, "job.json"))
		if err != nil {
			return "", err
		}
		var job WorkflowJob
		if json.Unmarshal(b, &job) != nil || filepath.Clean(job.Root) != root {
			return "", errors.New("job does not belong to this workspace")
		}
		return dir, nil
	}

	reviewLink := func(rel, mode string) string {
		return "/review?job=" + url.QueryEscape(rel) + "&mode=" + url.QueryEscape(mode)
	}
	render := func(w http.ResponseWriter, page webPage) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		page.Token = token
		page.ZDR = zdrActive()
		page.WorkspaceImport = workspaceImportAllowed(root)
		if page.WorkspaceImport {
			page.WorkspaceProjects = workspaceProjects(root)
		}
		if page.Help {
			page.ProjectProfiles = projectProfiles
		}
		cfg := loadConfig()
		page.Links = configuredLinks(cfg)
		page.AgenticAvailable = cfg.supportsAgentic()
		page.Provider, page.Model, page.ActiveProvider = cfg.Provider, cfg.Model, cfg.ProviderProfile
		page.EffectiveBudget = cfg.WorkflowBudget
		if cfg.configError != nil {
			page.ConfigIssue = cfg.configError.Error()
		}
		switch {
		case page.Overview != nil:
			page.ActiveSection = "overview"
		case page.Experiments != nil:
			page.ActiveSection = "experiments"
		case page.ConsoleSettings != nil || page.Profiles || page.Instructions != nil:
			page.ActiveSection = "settings"
		case page.Catalog != nil:
			page.ActiveSection = "models"
		case page.FreePrompt:
			page.ActiveSection = "prompt"
		case page.Workbook:
			page.ActiveSection = "workbook"
		case page.Project != nil:
			page.ActiveSection = "project"
		case page.Help || page.About != nil:
			page.ActiveSection = "help"
		default:
			page.ActiveSection = "deliveries"
		}
		for name, profile := range cfg.ProviderProfiles {
			provider := Config{Provider: profile.Provider}
			page.Providers = append(page.Providers, webProvider{
				Name: name, Label: name + " · " + profile.Model, Agentic: provider.supportsAgentic(),
			})
		}
		sort.Slice(page.Providers, func(i, j int) bool { return page.Providers[i].Name < page.Providers[j].Name })
		agentName, agent, agentErr := cfg.deliveryAgentProfile(root)
		if agentErr == nil {
			page.AgentProfile = agentName
			if page.Profiles {
				page.AgentStages = deliveryStages(agentName, agent)
				page.AgentRunner = agent.Runner
			}
		}
		var body bytes.Buffer
		if err := reviewHTML.ExecuteTemplate(&body, "web.html", page); err != nil {
			fmt.Fprintln(os.Stderr, "web template:", err)
			http.Error(w, "Unable to render workspace page", 500)
			return
		}
		if page.HTTPStatus != 0 {
			w.WriteHeader(page.HTTPStatus)
		}
		_, _ = w.Write(body.Bytes())
	}
	denyMethod := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "POST" {
			http.Error(w, "POST required", 405)
			return true
		}
		return false
	}
	originOK := func(w http.ResponseWriter, r *http.Request) bool {
		if denyMethod(w, r) {
			return false
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, e := url.Parse(origin)
			if e != nil || u.Host != r.Host || u.Scheme != "http" {
				http.Error(w, "cross-origin request refused", 403)
				return false
			}
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "cross-site request refused", 403)
			return false
		}
		return true
	}
	protected := func(w http.ResponseWriter, r *http.Request) bool {
		if !originOK(w, r) {
			return false
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", 400)
			return false
		}
		if r.PostForm.Get("csrf") != token {
			http.Error(w, "invalid request token", 403)
			return false
		}
		return true
	}
	mux.HandleFunc("/workspace/import", workspaceImportHandler(root, token, originOK))
	mux.HandleFunc("/workspace/project", func(w http.ResponseWriter, r *http.Request) {
		if !workspaceImportAllowed(root) || !protected(w, r) {
			if !workspaceImportAllowed(root) {
				http.Error(w, "Private workspace required", 403)
			}
			return
		}
		workspaceMu.Lock()
		defer workspaceMu.Unlock()
		unlock, err := lockDirectory(root)
		if err != nil {
			http.Error(w, "Workspace unavailable", 409)
			return
		}
		defer unlock()
		name := r.PostForm.Get("project")
		if !managedWorkspaceProject(root, name) {
			http.Error(w, "Not a managed import", 404)
			return
		}
		switch r.PostForm.Get("action") {
		case "download":
			data, err := projectWorkspaceZIP(root, name)
			if err != nil {
				http.Error(w, "Export refused: "+err.Error(), 409)
				return
			}
			downloadWorkspaceZIP(w, name+".zip", data)
		case "remove":
			if r.PostForm.Get("confirm") != name {
				http.Error(w, "Type the exact project name to remove it", 400)
				return
			}
			busy := false
			live.Range(func(_, _ any) bool { busy = true; return false })
			if busy {
				http.Error(w, "Wait for active deliveries before removing projects", 409)
				return
			}
			if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
				http.Error(w, "Removal incomplete; retry", 409)
				return
			}
			http.Redirect(w, r, "/?notice="+url.QueryEscape("Removed "+name+" from workspace"), 303)
		default:
			http.Error(w, "Unknown project action", 400)
		}
	})
	lab := &labWebState{status: "idle"}
	strata := &strataWebState{status: "Ready"}
	mux.HandleFunc("/strata", func(w http.ResponseWriter, r *http.Request) { strata.page(w, r, token, protected) })
	mux.HandleFunc("/model-lab", func(w http.ResponseWriter, r *http.Request) { lab.page(w, r, token, protected) })
	mux.HandleFunc("GET /help", func(w http.ResponseWriter, r *http.Request) {
		render(w, webPage{Title: "Help", Root: root, Help: true})
	})
	mux.HandleFunc("GET /about", func(w http.ResponseWriter, r *http.Request) {
		build := buildMetadata()
		render(w, webPage{Title: "About", Root: root, About: &build})
	})
	mux.HandleFunc("/workbook", func(w http.ResponseWriter, r *http.Request) {
		page := webPage{Title: "Spreadsheets", Root: root, Workbook: true}
		page.WorkbookPaths = workspaceWorkbookPaths(root)
		if r.Method == http.MethodGet {
			page.WorkbookInput = strings.TrimSpace(r.URL.Query().Get("file"))
		} else {
			if !protected(w, r) {
				return
			}
			page.WorkbookInput = strings.TrimSpace(r.PostForm.Get("file"))
			if r.PostForm.Get("action") != "preview" {
				page.WorkbookOutput = strings.TrimSpace(r.PostForm.Get("output"))
				page.WorkbookEdits = r.PostForm.Get("edits")
			}
		}
		if page.WorkbookInput != "" || r.Method != http.MethodGet {
			result, err := workbookOperation(r.Context(), root, page.WorkbookInput, page.WorkbookOutput, []byte(strings.TrimSpace(page.WorkbookEdits)))
			if err != nil {
				page.Error, page.HTTPStatus = err.Error(), http.StatusUnprocessableEntity
			} else if page.WorkbookOutput != "" {
				formatted, _ := json.MarshalIndent(result, "", "  ")
				page.WorkbookResult = string(formatted)
				page.Notice = "Saved a separate spreadsheet copy: " + page.WorkbookOutput
			} else {
				var preview struct {
					Sheets []workbookPreviewSheet `json:"sheets"`
				}
				if err := json.Unmarshal(result, &preview); err != nil {
					page.Error = "Could not display preview"
				} else {
					page.WorkbookSheets = preview.Sheets
				}
			}
		}
		render(w, page)
	})
	mux.HandleFunc("/project", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			if !protected(w, r) {
				return
			}
			action := saveProject
			if r.PostForm.Get("action") == "init" {
				action = initializeProject
			}
			if err := action(root, r.PostForm.Get("profile")); err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			http.Redirect(w, r, "/project", http.StatusSeeOther)
			return
		}
		project, err := readProject(root)
		page := webPage{Title: "Project", Root: root, Project: &project, ProjectProfiles: projectProfiles}
		if err != nil {
			page.Error = err.Error()
		}
		render(w, page)
	})
	mux.HandleFunc("/models", catalogWebHandler(root, render, protected))
	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		v := loadConsoleOverview(root, loadConfig())
		render(w, webPage{Title: "Overview", Root: root, Overview: &v})
	})
	mux.HandleFunc("/settings", consoleSettingsHandler(root, render, protected))
	experiments := &webExperimentState{}
	mux.HandleFunc("/experiments", experiments.handler(root, render, protected))
	mux.HandleFunc("/profiles", func(w http.ResponseWriter, r *http.Request) {
		page := webPage{Title: "Profiles", Root: root, Profiles: true}
		if r.Method == http.MethodGet {
			var err error
			page.ProfileDraft, page.ProfileRevision, err = profileDraft()
			if err != nil {
				page.Error = err.Error()
			} else if r.URL.Query().Get("saved") == "1" {
				page.Notice = "Profiles saved."
			}
			render(w, page)
			return
		}
		if !protected(w, r) {
			return
		}
		page.ProfileDraft, page.ProfileRevision = r.PostForm.Get("profiles"), r.PostForm.Get("revision")
		if err := saveProfileDraft(page.ProfileDraft, page.ProfileRevision); err != nil {
			page.HTTPStatus, page.Error = http.StatusUnprocessableEntity, err.Error()
			render(w, page)
			return
		}
		http.Redirect(w, r, "/profiles?saved=1", http.StatusSeeOther)
	})
	mux.HandleFunc("/prompt", func(w http.ResponseWriter, r *http.Request) {
		page := webPage{Title: "Free prompt", Root: root, FreePrompt: true}
		loadFiles := func(paths []string) {
			dirs, err := buildWebDirTree("", root)
			if err != nil {
				page.Error = err.Error()
				return
			}
			selected := make(map[string]string, len(paths))
			for _, path := range paths {
				selected[path] = ""
			}
			selectWebDraft(dirs, selected)
			page.Dirs, page.ContextSelected = dirs, len(selected) > 0
		}
		jsonResponse := strings.Contains(r.Header.Get("Accept"), "application/json")
		write := func(status int, payload any) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(payload)
		}
		fail := func(status int, err error) {
			if jsonResponse {
				write(status, map[string]string{"error": err.Error()})
				return
			}
			page.HTTPStatus, page.Error = status, err.Error()
			render(w, page)
		}
		dir, err := conversationDirectory(root)
		if err != nil {
			fail(http.StatusInternalServerError, err)
			return
		}
		if r.Method == http.MethodGet {
			id := r.URL.Query().Get("conversation")
			if id != "" {
				page.Conversation, err = readConversation(dir, id)
				if err != nil {
					fail(http.StatusNotFound, err)
					return
				}
				page.DraftProvider = page.Conversation.ProviderProfile
				if jsonResponse {
					write(http.StatusOK, page.Conversation)
					return
				}
			}
			page.Conversations, err = listConversations(dir)
			if err != nil {
				fail(http.StatusInternalServerError, err)
				return
			}
			if jsonResponse {
				write(http.StatusOK, page.Conversations)
				return
			}
			loadFiles(nil)
			render(w, page)
			return
		}
		if !protected(w, r) {
			return
		}
		id := r.PostForm.Get("conversation")
		switch r.PostForm.Get("action") {
		case "delete":
			if err := deleteConversation(dir, id); err != nil {
				fail(http.StatusUnprocessableEntity, err)
				return
			}
			if jsonResponse {
				write(http.StatusOK, map[string]string{"deleted": id})
				return
			}
			http.Redirect(w, r, "/prompt", http.StatusSeeOther)
			return
		case "", "send":
		default:
			fail(http.StatusBadRequest, errors.New("unknown conversation action"))
			return
		}
		page.Prompt = r.PostForm.Get("prompt")
		page.DraftProvider = r.PostForm.Get("provider_profile")
		page.PromptSystem = r.PostForm.Get("system_prompt")
		cfg := loadProviderConfig(page.DraftProvider)
		cfg.instructionRequest = instructionSettings{SystemPrompt: page.PromptSystem, Files: r.PostForm["instruction_files"]}
		paths := r.PostForm["files"]
		files := make([]*Node, 0, len(paths))
		for _, path := range paths {
			files = append(files, &Node{rel: path})
		}
		thread, reply, err := sendConversation(r.Context(), root, id, page.Prompt, cfg, files...)
		if err != nil {
			if !jsonResponse {
				loadFiles(paths)
			}
			page.Conversations, _ = listConversations(dir)
			if id != "" {
				page.Conversation, _ = readConversation(dir, id)
			}
			fail(http.StatusUnprocessableEntity, err)
			return
		}
		if jsonResponse {
			write(http.StatusOK, map[string]string{"reply": reply, "conversation": thread.ID})
			return
		}
		http.Redirect(w, r, "/prompt?conversation="+url.QueryEscape(thread.ID), http.StatusSeeOther)
	})
	mux.HandleFunc("/instructions", func(w http.ResponseWriter, r *http.Request) {
		page := webPage{Title: "System instructions", Root: root, SkillPaths: editableWorkspaceSkills(root)}
		var guidanceErr error
		page.ProjectGuidance, page.ProjectGuidanceSource, guidanceErr = projectGuidance(root)
		if guidanceErr != nil {
			page.Error = guidanceErr.Error()
		}
		if r.Method == http.MethodGet {
			settings, err := loadInstructionSettings(root)
			if err != nil {
				page.Error = err.Error()
			}
			page.Instructions = &settings
			page.BundledSkills = workspaceBundledSkills(root, settings, loadConfig().FreePromptTools)
			page.InstructionFiles = strings.Join(settings.Files, "\n")
			if r.URL.Query().Get("saved") == "1" {
				page.Notice = "Instructions saved for this workspace."
			}
			render(w, page)
			return
		}
		if !protected(w, r) {
			return
		}
		page.InstructionFiles = r.PostForm.Get("instruction_files")
		settings, err := loadInstructionSettings(root)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		settings.SystemPrompt = r.PostForm.Get("system_prompt")
		settings.SkipProjectInstructions = r.PostForm.Get("skip_project_instructions") == "1"
		settings.Files = nil
		page.BundledSkills = workspaceBundledSkills(root, settings, loadConfig().FreePromptTools)
		for _, line := range strings.Split(page.InstructionFiles, "\n") {
			if path := strings.TrimSpace(line); path != "" {
				settings.Files = append(settings.Files, path)
			}
		}
		if err := saveInstructionSettings(root, settings); err != nil {
			page.Instructions, page.Error = &settings, err.Error()
			page.HTTPStatus = http.StatusUnprocessableEntity
			render(w, page)
			return
		}
		http.Redirect(w, r, "/instructions?saved=1", http.StatusSeeOther)
	})
	mux.HandleFunc("/instructions/edit", func(w http.ResponseWriter, r *http.Request) {
		page := webPage{Title: "Edit instructions", Root: root}
		if r.Method == http.MethodGet {
			path := r.URL.Query().Get("path")
			if name := r.URL.Query().Get("skill"); name != "" {
				path = skillsDirectory + "/" + name + "/SKILL.md"
			}
			draft, err := standardInstructionDraft(root, path)
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			page.InstructionPath, page.InstructionDraft = path, draft
			render(w, page)
			return
		}
		if !protected(w, r) {
			return
		}
		page.InstructionPath = r.PostForm.Get("path")
		page.InstructionDraft = strings.ReplaceAll(r.PostForm.Get("markdown"), "\r\n", "\n")
		if r.PostForm.Get("action") == "toggle" {
			if err := toggleStandardSkill(root, page.InstructionPath, loadConfig().FreePromptTools...); err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
		} else if err := saveStandardInstruction(root, page.InstructionPath, page.InstructionDraft); err != nil {
			page.HTTPStatus, page.Error = http.StatusUnprocessableEntity, err.Error()
			render(w, page)
			return
		}
		http.Redirect(w, r, "/instructions?saved=1", http.StatusSeeOther)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != "GET" {
			http.Error(w, "GET required", 405)
			return
		}
		showHidden := r.URL.Query().Get("hidden") == "1"
		dirs, err := buildWebDirTree("", root, showHidden)
		page := webPage{ShowHidden: showHidden, Title: "Pack a parcel", Root: root, Sessions: listWebSessions(root), Dirs: dirs, Notice: r.URL.Query().Get("notice")}
		if from := r.URL.Query().Get("from"); from != "" {
			dir, err := webJobDir(from)
			if err == nil {
				data, err := os.ReadFile(filepath.Join(dir, "job.json"))
				var job WorkflowJob
				if err == nil && json.Unmarshal(data, &job) == nil && job.Root == root {
					prompt, err := os.Open(filepath.Join(dir, "prompt.txt"))
					if err == nil {
						data, readErr := io.ReadAll(io.LimitReader(prompt, (1<<20)+1))
						prompt.Close()
						if readErr == nil && len(data) <= 1<<20 {
							page.Prompt = string(data)
						}
					}
					page.AgenticSelected = job.Agentic
					page.DraftProvider = job.ProviderProfile
					selectWebDraft(page.Dirs, job.Files)
					page.Notice = "Loaded available files into a new draft. Enter a prompt to continue."
					if page.Prompt != "" {
						page.Notice = "Loaded the original prompt and available files into a new draft."
					}
				}
			}
		}
		if err != nil {
			page.Error = err.Error()
		}
		render(w, page)
	})
	mux.HandleFunc("/git", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET required", http.StatusMethodNotAllowed)
			return
		}
		query := r.URL.Query()
		scope, mode, hash := query.Get("path"), query.Get("diff"), query.Get("commit")
		view := &webGitHistory{Scope: scope, Local: query.Get("local") == "1"}
		page := webPage{Title: "Git history", Root: root, Git: view}
		ctx := r.Context()
		history, err := openGitHistory(ctx, root, scope)
		if err != nil {
			page.Error = err.Error()
			render(w, page)
			return
		}
		view.Label, view.Upstream = history.scopeLabel(), history.upstreamLabel()
		view.Commits, err = history.log(ctx, view.Local)
		if err != nil {
			page.Error = err.Error()
		}
		if mode != "" {
			patch, err := history.diff(ctx, mode, hash)
			if err != nil {
				view.Patch = []webLine{{Text: err.Error()}}
			} else {
				view.Patch = formatWebDiff(gitPatchLines(patch), false)
			}
			view.DiffTitle = gitDiffTitle(mode, hash, history)
		}
		render(w, page)
	})
	mux.HandleFunc("/mkdocs", func(w http.ResponseWriter, r *http.Request) {
		if !protected(w, r) {
			return
		}
		paths := r.PostForm["files"]
		if len(paths) == 0 || len(paths) > 20000 {
			http.Error(w, "select source files for the site", http.StatusBadRequest)
			return
		}
		files, err := selectPaths(root, paths, r.PostForm.Get("show_hidden") == "1")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cfg := loadProviderConfig(r.PostForm.Get("provider_profile"))
		cfg.instructionRequest = instructionSettings{SystemPrompt: r.PostForm.Get("system_prompt"), Files: r.PostForm["instruction_files"]}
		ctx := withWorkflowEvents(r.Context(), func(workflowEvent) {})
		result, err := exportMkDocs(ctx, root, files, r.PostForm.Get("prompt"), cfg)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(result.ZIP))
		http.ServeFile(w, r, result.ZIP)
	})
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		workspaceMu.Lock()
		defer workspaceMu.Unlock()
		if !protected(w, r) {
			return
		}
		prompt := strings.TrimSpace(r.PostForm.Get("prompt"))
		selected := r.PostForm["files"]
		if prompt == "" || len(selected) == 0 || len(selected) > 20000 {
			http.Error(w, "select files and provide a prompt", 400)
			return
		}
		files, err := selectPaths(root, selected, r.PostForm.Get("show_hidden") == "1")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		agentic := r.PostForm.Get("agentic") == "1"
		cfg := loadProviderConfig(r.PostForm.Get("provider_profile"))
		cfg.instructionRequest = instructionSettings{
			SystemPrompt: r.PostForm.Get("system_prompt"),
			Files:        r.PostForm["instruction_files"],
		}
		if cfg.configError != nil {
			http.Error(w, cfg.configError.Error(), 400)
			return
		}
		if agentic && !cfg.supportsAgentic() {
			http.Error(w, "Agentic mode is unavailable for the selected provider.", 400)
			return
		}
		// Stream progress into the saved delivery page while the worker runs independently.
		started := make(chan string, 1)
		failed := make(chan error, 1)
		go func() {
			var dir string
			progress := deliveryProgress{stage: "Sending to " + cfg.Model}
			defer func() {
				if dir != "" {
					live.Delete(dir)
				}
			}()
			ctx := withWorkflowEvents(context.Background(), func(event workflowEvent) {
				switch event.Type {
				case "job":
					dir = event.Job
					live.Store(dir, progress)
					started <- filepath.Base(filepath.Dir(dir)) + "/" + filepath.Base(dir)
				case "status":
					progress.stage = event.Message
				case "usage":
					progress.usage = event
				}
				if dir != "" && (event.Type == "status" || event.Type == "usage") {
					live.Store(dir, progress)
				}
			})
			if err := workflowSendConfigured(ctx, root, files, prompt, agentic, cfg); err != nil {
				if dir == "" {
					failed <- err
				} else {
					if !zdrActive() {
						fmt.Fprintln(os.Stderr, "Pipkin web submission:", err)
					}
				}
			}
		}()
		select {
		case rel := <-started:
			http.Redirect(w, r, reviewLink(rel, "submitted"), http.StatusSeeOther)
		case err := <-failed:
			http.Error(w, "Could not start delivery: "+err.Error(), 500)
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/review", func(w http.ResponseWriter, r *http.Request) {
		reviewMu.Lock()
		defer reviewMu.Unlock()
		if r.Method != "GET" {
			http.Error(w, "GET required", 405)
			return
		}
		rel := r.URL.Query().Get("job")
		dir, err := scopedJob(rel)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		data, err := os.ReadFile(filepath.Join(dir, "job.json"))
		if err != nil {
			http.Error(w, "unknown job", 404)
			return
		}
		var info WorkflowJob
		if json.Unmarshal(data, &info) != nil {
			http.Error(w, "invalid job", 500)
			return
		}
		mode := r.URL.Query().Get("mode")
		if mode != "current" {
			mode = "submitted"
		}
		page := webPage{Title: "Review", Job: rel, JobInfo: info, Prompt: savedPrompt(dir), Mode: mode, Root: info.Root, Notice: r.URL.Query().Get("notice")}
		if info.Status == "running" {
			page.Stage = "Waiting for delivery update"
			if value, ok := live.Load(dir); ok {
				progress := value.(deliveryProgress)
				page.Stage, page.Progress = progress.stage, progress.usage
			}
			render(w, page)
			return
		}
		if info.Status != "completed" {
			page.Error = info.Error
			render(w, page)
			return
		}
		rv, err := workflowReview(dir)
		if err != nil {
			page.Error = err.Error()
			render(w, page)
			return
		}
		decisions, err := loadDecisions(dir)
		if err != nil {
			page.Error = err.Error()
			render(w, page)
			return
		}
		page.ReviewRevision = decisions.Revision
		for index, f := range reviewableFiles(rv) {
			decision := decisions.Decisions[f.Path]
			switch decision {
			case decisionApproved:
				page.Approved++
			case decisionRejected:
				page.Rejected++
			default:
				page.Pending++
			}
			if decisions.Applied[f.Path] {
				page.Applied++
			} else if decision == decisionApproved {
				page.ReadyToCopy++
			}
			page.Files = append(page.Files, webFile{Anchor: fmt.Sprintf("file-%d", index+1), Path: f.Path, Status: f.Status, WorkspaceStatus: f.WorkspaceStatus, Decision: decision, Applied: decisions.Applied[f.Path], Diff: webDiff(f, mode)})
		}
		render(w, page)
	})
	mux.HandleFunc("/decision", func(w http.ResponseWriter, r *http.Request) {
		reviewMu.Lock()
		defer reviewMu.Unlock()
		if !protected(w, r) {
			return
		}
		rel := r.PostForm.Get("job")
		dir, err := scopedJob(rel)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		rv, err := workflowReview(dir)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		d, err := loadDecisions(dir)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if revision := r.PostForm.Get("revision"); revision != "" && revision != fmt.Sprint(d.Revision) {
			http.Error(w, "Review changed; reload before deciding", 409)
			return
		}
		action := r.PostForm.Get("action")
		path := r.PostForm.Get("path")
		value := ""
		switch action {
		case "approve", "approve-all":
			value = decisionApproved
		case "reject", "reject-all":
			value = decisionRejected
		case "reset":
			value = ""
		default:
			http.Error(w, "unknown decision", 400)
			return
		}
		valid := false
		for _, f := range reviewableFiles(rv) {
			if strings.HasSuffix(action, "-all") || f.Path == path {
				valid = true
				if d.Applied[f.Path] {
					continue
				}
				if value == "" {
					delete(d.Decisions, f.Path)
				} else {
					d.Decisions[f.Path] = value
				}
			}
		}
		if !valid {
			http.Error(w, "unknown file", 400)
			return
		}
		if err := saveDecisions(dir, d); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		destination := reviewLink(rel, r.PostForm.Get("mode"))
		if path != "" {
			for index, file := range reviewableFiles(rv) {
				if file.Path == path {
					destination += fmt.Sprintf("#file-%d", index+1)
					break
				}
			}
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)
	})
	mux.HandleFunc("/copy", func(w http.ResponseWriter, r *http.Request) {
		if zdrActive() && !workspaceImportAllowed(root) {
			http.Error(w, retentionBlocked().Error(), 403)
			return
		}
		reviewMu.Lock()
		defer reviewMu.Unlock()
		if !protected(w, r) {
			return
		}
		rel := r.PostForm.Get("job")
		dir, err := scopedJob(rel)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		rv, err := workflowReview(dir)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		files := reviewableFiles(rv)
		d, err := loadDecisions(dir)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if revision := r.PostForm.Get("revision"); (zdrActive() || revision != "") && revision != fmt.Sprint(d.Revision) {
			http.Error(w, "Review changed; reload before copying", 409)
			return
		}
		for _, f := range files {
			if !d.Applied[f.Path] && d.Decisions[f.Path] != decisionApproved && d.Decisions[f.Path] != decisionRejected {
				http.Error(w, "review every change before copying", 409)
				return
			}
		}
		if r.PostForm.Get("confirm") != "COPY" {
			http.Error(w, "explicit COPY confirmation required", 400)
			return
		}
		n, err := copyApprovedChangesScoped(dir, files, &d, true)
		if err != nil {
			http.Error(w, "Copy blocked: "+err.Error(), 409)
			return
		}
		http.Redirect(w, r, "/review?job="+url.QueryEscape(rel)+"&notice="+url.QueryEscape(fmt.Sprintf("Copied %d approved files. Rejected files left untouched.", n)), http.StatusSeeOther)
	})
	mux.HandleFunc("/workspace/changes", func(w http.ResponseWriter, r *http.Request) {
		reviewMu.Lock()
		defer reviewMu.Unlock()
		if !protected(w, r) {
			return
		}
		if r.PostForm.Get("confirm") != "EXPORT" {
			http.Error(w, "Explicit export required", 400)
			return
		}
		dir, err := scopedJob(r.PostForm.Get("job"))
		if err != nil {
			http.Error(w, "Unknown delivery", 400)
			return
		}
		unlock, err := lockDirectory(dir)
		if err != nil {
			http.Error(w, "Delivery unavailable", 409)
			return
		}
		defer unlock()
		d, err := loadDecisions(dir)
		if err != nil || r.PostForm.Get("revision") != fmt.Sprint(d.Revision) {
			http.Error(w, "Review changed; reload before exporting", 409)
			return
		}
		rv, err := workflowReview(dir)
		if err != nil {
			http.Error(w, "Review unavailable", 409)
			return
		}
		data, err := approvedWorkspaceZIP(dir, rv, d)
		if err != nil {
			http.Error(w, "Export refused: "+err.Error(), 409)
			return
		}
		downloadWorkspaceZIP(w, "pipkin-approved-changes.zip", data)
	})
	return retentionWeb(mux)
}
func serveWeb(raw, root string) error {
	if zdrActive() && (filepath.Clean(root) == "/tmp/workspace" || os.Getenv("PIPKIN_ZDR_WEB_IMPORT") == "1") {
		// The caller's workspace may be outside the write-confined session.
		root = filepath.Join(zdrSession, "workspace")
		if err := os.MkdirAll(root, 0700); err != nil {
			return err
		}
	}
	addr, err := parseListen(raw)
	if err != nil {
		return err
	}
	bind := addr
	if os.Getenv("PIPKIN_WEB_CONTAINER") == "1" && !zdrActive() {
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return err
		}
		bind = net.JoinHostPort("0.0.0.0", port)
	}
	server := &http.Server{Addr: bind, Handler: localWebHost(addr, webHandlerForRoot(root)), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10}
	fmt.Fprintln(os.Stderr, "Pipkin web UI: http://"+addr)
	return server.ListenAndServe()
}
