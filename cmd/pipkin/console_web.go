package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Console data is workspace-scoped. Older jobs without a ledger are counted
// separately so that missing billing data is not mistaken for free inference.
type consoleOverview struct {
	Deliveries, Running, Completed, Failed, Unreported, Unreadable int
	Truncated                                                      bool
	Usage                                                          benchmarkSummary
	Recent                                                         []webSession
	Budget                                                         WorkflowBudget
	ProfileCount                                                   int
	CatalogueFresh                                                 bool
}

func loadConsoleOverview(root string, cfg Config) consoleOverview {
	v := consoleOverview{Budget: cfg.WorkflowBudget, ProfileCount: len(cfg.ProviderProfiles)}
	if c, e := readCatalog(catalogPath()); e == nil {
		v.CatalogueFresh = catalogFresh(c)
	}
	sessions := listWebSessions(root)
	v.Deliveries = len(sessions)
	v.Recent = sessions[:min(8, len(sessions))]
	var runs []benchmarkRun
	for i, s := range sessions {
		switch s.Status {
		case "running":
			v.Running++
		case "completed":
			v.Completed++
		case "failed":
			v.Failed++
		}
		if i >= 200 {
			v.Truncated = true
			continue
		}
		dir, e := webJobDir(s.Project + "/" + s.ID)
		if e != nil {
			v.Unreadable++
			continue
		}
		var j WorkflowJob
		if e = readConsoleJSON(filepath.Join(dir, "job.json"), &j, 8<<20); e != nil || j.Root != root {
			v.Unreadable++
			continue
		}
		if len(j.ModelCalls) == 0 {
			v.Unreported++
			continue
		}
		runs = append(runs, benchmarkRun{Arm: "workspace", Status: j.Status, Job: &j})
	}
	v.Usage = benchmarkSummaries(runs)["workspace"]
	return v
}
func readConsoleJSON(path string, target any, limit int64) error {
	info, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular record")
	}
	f, e := openCheckedFile(path, info)
	if e != nil {
		return e
	}
	defer f.Close()
	return decodeBoundedJSON(f, target, limit)
}
func displayUSD(micros int64) string { return fmt.Sprintf("$%.6f", float64(micros)/1e6) }
func displayOptionalUSD(micros *int64) string {
	if micros == nil {
		return "Unknown"
	}
	return displayUSD(*micros)
}
func displayPercent(v *float64) string {
	if v == nil {
		return "Unknown"
	}
	return fmt.Sprintf("%.1f%%", *v*100)
}
func displayCount(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
func displayDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	return fmt.Sprintf("%.1f s", float64(ms)/1000)
}

type consoleRoute struct{ Kind, Name, Profile string }
type consoleAgent struct {
	Name, Runner string
	Routes       []consoleRoute
}
type consolePrice struct {
	Key   string
	Rates TokenRates
}
type consoleProvider struct {
	Name                          string
	Profile                       ProviderProfile
	Effective                     Config
	CredentialStatus, PriceStatus string
	SavedDefault, Active          bool
}
type consoleSettings struct {
	RuntimeProfiles                        []consoleProvider
	EditProvider                           *consoleProvider
	SavedProvider, SavedAgent, ActiveAgent string
	EnvironmentOverride                    bool
	Revision                               string
	Budget                                 WorkflowBudget
	EffectiveBudget                        WorkflowBudget
	Agent                                  string
	Agents                                 []consoleAgent
	Routes                                 []consoleRoute
	Prices                                 []consolePrice
}

func consoleAgentNames(cfg Config) []string {
	names := map[string]bool{"builtin": true, "focused": true, "thorough": true}
	for _, p := range projectProfiles {
		names["project:"+p.ID] = true
	}
	for n := range cfg.AgentProfiles {
		names[n] = true
	}
	var out []string
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
func loadConsoleSettings(root, requested string, edit ...string) (*consoleSettings, error) {
	raw, e := readProfileConfig(configPath())
	if e != nil {
		return nil, e
	}
	var saved profileSettings
	if e = json.Unmarshal(raw, &saved); e != nil {
		return nil, e
	}
	cfg := loadConfig()
	v := &consoleSettings{Revision: profileRevision(raw), Budget: saved.WorkflowBudget, EffectiveBudget: cfg.WorkflowBudget, SavedProvider: saved.ProviderProfile, SavedAgent: saved.AgentProfile, EnvironmentOverride: os.Getenv("PIPKIN_PROVIDER") != "" || os.Getenv("PIPKIN_PROVIDER_PROFILE") != ""}
	v.ActiveAgent, _, _ = cfg.deliveryAgentProfile(root)
	for name, p := range saved.ProviderProfiles {
		c := loadProviderConfig(name)
		row := consoleProvider{Name: name, Profile: p, Effective: c, SavedDefault: name == saved.ProviderProfile, Active: name == cfg.ProviderProfile}
		switch {
		case c.configError != nil:
			row.CredentialStatus = "Invalid route"
		case c.APIKeyEnv == "":
			row.CredentialStatus = "No key required"
		case os.Getenv(c.APIKeyEnv) != "":
			row.CredentialStatus = "Key configured"
		default:
			row.CredentialStatus = "Key missing"
		}
		if c.configError == nil {
			if _, ok := ratesFor(c); ok {
				if _, manual := c.TokenPrices[c.Provider+"/"+c.Model]; manual {
					row.PriceStatus = "Operator override"
				} else {
					row.PriceStatus = "Published estimate"
				}
			}
		}
		if row.PriceStatus == "" {
			row.PriceStatus = "Unknown"
		}
		v.RuntimeProfiles = append(v.RuntimeProfiles, row)
		if len(edit) > 0 && edit[0] == name {
			copy := row
			v.EditProvider = &copy
		}
	}
	sort.Slice(v.RuntimeProfiles, func(i, j int) bool { return v.RuntimeProfiles[i].Name < v.RuntimeProfiles[j].Name })
	if requested == "" {
		requested = v.ActiveAgent
		if requested == "" {
			requested = "builtin"
		}
	}
	for _, name := range consoleAgentNames(cfg) {
		p, e := consoleAgentProfile(cfg, name)
		if e != nil {
			continue
		}
		a := consoleAgent{Name: name, Runner: p.Runner}
		for _, stage := range deliveryStages(name, p) {
			if stage.Kind == "validate" {
				continue
			}
			a.Routes = append(a.Routes, consoleRoute{stage.Kind, stage.Name, p.StageProviders[stage.Name]})
			if a.Routes[len(a.Routes)-1].Profile == "" {
				a.Routes[len(a.Routes)-1].Profile = p.StageProviders[stage.Kind]
			}
		}
		v.Agents = append(v.Agents, a)
		if name == requested {
			v.Agent = name
			v.Routes = a.Routes
		}
	}
	if v.Agent == "" {
		return nil, errors.New("unknown workflow profile")
	}
	for k, r := range saved.TokenPrices {
		v.Prices = append(v.Prices, consolePrice{k, r})
	}
	sort.Slice(v.Prices, func(i, j int) bool { return v.Prices[i].Key < v.Prices[j].Key })
	return v, nil
}
func consoleAgentProfile(cfg Config, name string) (AgentProfile, error) {
	return cfg.agentProfileByName(name)
}
func formLimit(r *http.Request, name string, ceiling int64) (int64, error) {
	s := strings.TrimSpace(r.PostForm.Get(name))
	if s == "" {
		return 0, nil
	}
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || n < 0 || n > ceiling {
		return 0, fmt.Errorf("invalid %s (0–%d)", name, ceiling)
	}
	return n, nil
}

// Decimal dollars are parsed exactly (up to six fractional digits).
func parseDollarMicros(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 || parts[0] == "" {
		return 0, errors.New("enter a nonnegative USD amount with up to six decimal places")
	}
	for _, p := range parts {
		for _, c := range p {
			if c < '0' || c > '9' {
				return 0, errors.New("invalid USD amount")
			}
		}
	}
	whole, e := strconv.ParseInt(parts[0], 10, 64)
	if e != nil || whole > 1000000 {
		return 0, errors.New("USD limit exceeds 1000000")
	}
	frac := int64(0)
	if len(parts) == 2 {
		if len(parts[1]) > 6 {
			return 0, errors.New("use up to six decimal places")
		}
		frac, e = strconv.ParseInt(parts[1]+strings.Repeat("0", 6-len(parts[1])), 10, 64)
		if e != nil {
			return 0, e
		}
	}
	return whole*1000000 + frac, nil
}
func formBudget(r *http.Request, prefix string) (WorkflowBudget, error) {
	t, e := formLimit(r, prefix+"tokens", 1_000_000_000)
	if e != nil {
		return WorkflowBudget{}, e
	}
	c, e := formLimit(r, prefix+"calls", 100000)
	if e != nil {
		return WorkflowBudget{}, e
	}
	d, e := parseDollarMicros(r.PostForm.Get(prefix + "usd"))
	return WorkflowBudget{t, d, int(c)}, e
}

// Update only the selected field, preserving unrelated configuration, and
// reject stale edits from other browser tabs, TUI or CLI.
func updateConsoleSettings(r *http.Request) error {
	path := configPath()
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	} else if !os.IsNotExist(e) {
		return e
	}
	return withFileLock(path+".lock", func() error {
		raw, e := readProfileConfig(path)
		if e != nil {
			return e
		}
		if profileRevision(raw) != r.PostForm.Get("revision") {
			return errors.New("Settings changed. Reload before saving.")
		}
		var saved profileSettings
		if e = json.Unmarshal(raw, &saved); e != nil {
			return e
		}
		var merged map[string]json.RawMessage
		if e = json.Unmarshal(raw, &merged); e != nil {
			return e
		}
		if merged == nil {
			merged = map[string]json.RawMessage{}
		}
		var key string
		var val any
		switch r.PostForm.Get("action") {
		case "budget":
			b, e := formBudget(r, "budget_")
			if e != nil {
				return e
			}
			saved.WorkflowBudget = b
			key = "workflow_budget"
			val = b
		case "routes":
			name := r.PostForm.Get("agent")
			cfg := Config{AgentProfiles: saved.AgentProfiles}
			p, e := consoleAgentProfile(cfg, name)
			if e != nil {
				return e
			}
			p.StageProviders = map[string]string{}
			for _, s := range deliveryStages(name, p) {
				if s.Kind == "validate" {
					continue
				}
				route := r.PostForm.Get("route_" + s.Name)
				if route != "" {
					if p, ok := saved.ProviderProfiles[route]; !ok || !(Config{Provider: p.Provider}).supportsAgentic() {
						return errors.New("unknown or non-text provider profile")
					}
					p.StageProviders[s.Name] = route
				}
			}
			if saved.AgentProfiles == nil {
				saved.AgentProfiles = map[string]AgentProfile{}
			}
			saved.AgentProfiles[name] = p
			key = "agent_profiles"
			val = saved.AgentProfiles
		case "save-provider":
			name := strings.TrimSpace(r.PostForm.Get("name"))
			if !validRemoteID(name) {
				return errors.New("use a safe profile name")
			}
			old, exists := saved.ProviderProfiles[name]
			if exists != (r.PostForm.Get("editing") == "1") {
				return errors.New("profile already exists or was removed; reload the editor")
			}
			p := old
			p.Provider = r.PostForm.Get("provider")
			p.Model = strings.TrimSpace(r.PostForm.Get("model"))
			p.BaseURL = strings.TrimSpace(r.PostForm.Get("base_url"))
			p.APIKeyEnv = strings.TrimSpace(r.PostForm.Get("key_env"))
			if !validCatalogModelID(p.Model) || !((Config{Provider: p.Provider}).supportsAgentic()) {
				return errors.New("choose a supported transport and exact model ID")
			}
			if p.APIKeyEnv != "" && !validEnvKey(p.APIKeyEnv) {
				return errors.New("enter the environment variable name, not an API key")
			}
			contextBytes, e := formLimit(r, "context_bytes", 1<<28)
			if e != nil {
				return e
			}
			outputTokens, e := formLimit(r, "output_tokens", 1<<24)
			if e != nil {
				return e
			}
			p.MaxContextBytes = int(contextBytes)
			p.MaxOutputTokens = int(outputTokens)
			route, e := consoleProfileRoute(p)
			if e != nil {
				return e
			}
			if e = validateProviderRouting(route); e != nil {
				return e
			}
			if saved.ProviderProfiles == nil {
				saved.ProviderProfiles = map[string]ProviderProfile{}
			}
			saved.ProviderProfiles[name] = p
			key = "provider_profiles"
			val = saved.ProviderProfiles
		case "default-provider":
			name := r.PostForm.Get("name")
			if name != "" {
				if _, ok := saved.ProviderProfiles[name]; !ok {
					return errors.New("unknown provider profile")
				}
			}
			saved.ProviderProfile = name
			key = "provider_profile"
			val = name
		case "delete-provider":
			name := r.PostForm.Get("name")
			if _, ok := saved.ProviderProfiles[name]; !ok {
				return errors.New("unknown provider profile")
			}
			if saved.ProviderProfile == name || os.Getenv("PIPKIN_PROVIDER_PROFILE") == name {
				return errors.New("clear the default/active profile before removing it")
			}
			for agent, p := range saved.AgentProfiles {
				for _, route := range p.StageProviders {
					if route == name {
						return fmt.Errorf("profile is used by workflow %s", agent)
					}
				}
			}
			delete(saved.ProviderProfiles, name)
			key = "provider_profiles"
			val = saved.ProviderProfiles
		case "default-agent":
			name := r.PostForm.Get("name")
			if name != "project" {
				if _, e := (Config{AgentProfiles: saved.AgentProfiles}).agentProfileByName(name); e != nil {
					return e
				}
			}
			saved.AgentProfile = name
			key = "agent_profile"
			val = name
		case "clone-agent":
			name := strings.TrimSpace(r.PostForm.Get("name"))
			if !validRemoteID(name) || name == "project" || name == "builtin" || name == "focused" || name == "thorough" {
				return errors.New("choose a new safe workflow name")
			}
			if _, exists := saved.AgentProfiles[name]; exists {
				return errors.New("workflow name already exists")
			}
			base := r.PostForm.Get("source")
			p, e := (Config{AgentProfiles: saved.AgentProfiles}).agentProfileByName(base)
			if e != nil {
				return e
			}
			runner := r.PostForm.Get("runner")
			if runner != "builtin" && runner != "langgraph" {
				return errors.New("choose builtin or langgraph")
			}
			p.Runner = runner
			// Cloning a project workflow changes its stage names. Preserve kind routes
			// but do not silently attach exact project-specific routes to the wrong stage.
			if strings.HasPrefix(base, "project:") {
				routes := map[string]string{}
				for _, stage := range deliveryStages(base, p) {
					if v := p.StageProviders[stage.Kind]; v != "" {
						routes[stage.Kind] = v
					}
				}
				p.StageProviders = routes
			}
			if saved.AgentProfiles == nil {
				saved.AgentProfiles = map[string]AgentProfile{}
			}
			saved.AgentProfiles[name] = p
			key = "agent_profiles"
			val = saved.AgentProfiles
		case "price", "delete-price":
			k := strings.TrimSpace(r.PostForm.Get("price_key"))
			provider, model, ok := strings.Cut(k, "/")
			if !ok || !validRemoteID(provider) || !validCatalogModelID(model) {
				return errors.New("use provider/exact-model-id for pricing")
			}
			if saved.TokenPrices == nil {
				saved.TokenPrices = map[string]TokenRates{}
			}
			if r.PostForm.Get("action") == "delete-price" {
				delete(saved.TokenPrices, k)
			} else {
				vals := make([]float64, 4)
				for i, n := range []string{"input", "output", "cache_read", "cache_write"} {
					v, e := strconv.ParseFloat(r.PostForm.Get(n), 64)
					if e != nil {
						return fmt.Errorf("enter %s rate", n)
					}
					vals[i] = v
				}
				rates := TokenRates{vals[0], vals[1], vals[2], vals[3]}
				if !rates.valid() {
					return errors.New("invalid token rates")
				}
				saved.TokenPrices[k] = rates
			}
			key = "token_prices"
			val = saved.TokenPrices
		default:
			return errors.New("unknown settings action")
		}
		if e = validateProfileSettings(saved); e != nil {
			return e
		}
		b, e := json.Marshal(val)
		if e != nil {
			return e
		}
		merged[key] = b
		b, e = json.MarshalIndent(merged, "", "  ")
		if e != nil {
			return e
		}
		if len(b)+1 > maxProfileConfigBytes {
			return errors.New("config exceeds size limit")
		}
		return atomicFile(path, append(b, '\n'), 0600)
	})
}

func consoleSettingsHandler(root string, render func(http.ResponseWriter, webPage), protected func(http.ResponseWriter, *http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := webPage{Title: "Workflow settings", Root: root, ConsoleSettings: &consoleSettings{}}
		agent := r.URL.Query().Get("agent")
		edit := r.URL.Query().Get("edit_profile")
		if r.Method != http.MethodGet {
			if !protected(w, r) {
				return
			}
			agent = r.PostForm.Get("agent")
			if e := updateConsoleSettings(r); e != nil {
				page.Error = e.Error()
				page.HTTPStatus = 422
			} else {
				target := "/settings?saved=1"
				switch r.PostForm.Get("action") {
				case "routes":
					target += "&agent=" + url.QueryEscape(agent) + "#stage-routing"
				case "clone-agent":
					target += "&agent=" + url.QueryEscape(r.PostForm.Get("name")) + "#stage-routing"
				case "save-provider", "delete-provider", "default-provider":
					target += "#runtime-profiles"
				case "price", "delete-price":
					target += "#prices"
				}
				http.Redirect(w, r, target, 303)
				return
			}
		}
		if r.URL.Query().Get("saved") == "1" {
			page.Notice = "Settings saved. New workflows will use the updated configuration."
		}
		v, e := loadConsoleSettings(root, agent, edit)
		if e != nil {
			page.Error = e.Error()
			page.HTTPStatus = 422
		} else {
			page.ConsoleSettings = v
		}
		render(w, page)
	}
}

// Keep io imported here for the shared bounded download helper.
func copyConsoleRecord(w http.ResponseWriter, path string, limit int64) error {
	info, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("invalid or oversized record")
	}
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	_, e = io.CopyN(w, f, info.Size())
	return e
}
func consoleWorkspaceKey(root string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.Clean(root))))
}

// Resolve only explicit profile settings and provider defaults; never borrow
// another provider's environment overrides when validating a saved route.
func consoleProfileRoute(p ProviderProfile) (Config, error) {
	c := Config{Provider: p.Provider, BaseURL: p.BaseURL, Model: p.Model, APIKeyEnv: p.APIKeyEnv}
	var defaults ProviderProfile
	if isLocalProvider(p.Provider) {
		defaults = ProviderProfile{BaseURL: localProviderBase(p.Provider)}
	} else {
		provider := p.Provider
		if provider == "openai-archive" {
			provider = "openai"
		}
		var ok bool
		defaults, ok = officialCatalogRoute(provider)
		if !ok {
			return c, errors.New("unsupported provider")
		}
	}
	if c.BaseURL == "" {
		c.BaseURL = defaults.BaseURL
	}
	if c.APIKeyEnv == "" {
		c.APIKeyEnv = defaults.APIKeyEnv
	}
	return c, nil
}
