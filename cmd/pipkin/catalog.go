package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

const catalogURL = "https://models.dev/api.json?type=all"
const catalogLimit = 32 << 20
const catalogMaxAge = 24 * time.Hour

type catalogModel struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Status           string          `json:"status,omitempty"`
	Type             string          `json:"type,omitempty"`
	ToolCall         bool            `json:"tool_call"`
	Reasoning        bool            `json:"reasoning"`
	StructuredOutput bool            `json:"structured_output"`
	Attachment       bool            `json:"attachment"`
	Modalities       json.RawMessage `json:"modalities,omitempty"`
	Limit            struct {
		Context int `json:"context"`
		Output  int `json:"output"`
		Input   int `json:"input"`
	} `json:"limit"`
	Cost map[string]json.RawMessage `json:"cost,omitempty"`
}
type catalogProvider struct {
	Name   string                  `json:"name"`
	Models map[string]catalogModel `json:"models"`
}
type modelCatalog struct {
	Source    string                     `json:"source"`
	FetchedAt time.Time                  `json:"fetched_at"`
	Providers map[string]catalogProvider `json:"providers"`
}

func catalogPath() string { return filepath.Join(filepath.Dir(configPath()), "model-catalog.json") }
func catalogGET(ctx context.Context, client *http.Client, endpoint string, headers http.Header, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("catalog request returned HTTP %d", res.StatusCode)
	}
	return decodeBoundedJSON(res.Body, target, catalogLimit)
}
func refreshCatalog(ctx context.Context, client *http.Client, endpoint, path string) (modelCatalog, error) {
	c := modelCatalog{Source: catalogURL, FetchedAt: time.Now().UTC()}
	if err := catalogGET(ctx, client, endpoint, nil, &c.Providers); err != nil {
		return c, err
	}
	count := 0
	for _, p := range c.Providers {
		count += len(p.Models)
	}
	if count == 0 {
		return c, errors.New("empty model catalogue")
	}
	b, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	if len(b) > catalogLimit {
		return c, errors.New("catalogue exceeds cache limit")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return c, err
	}
	return c, atomicFile(path, b, 0600)
}
func readCatalog(path string) (modelCatalog, error) {
	var c modelCatalog
	info, err := os.Lstat(path)
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() {
		return c, errors.New("catalogue cache must be a regular file")
	}
	f, err := openCheckedFile(path, info)
	if err != nil {
		return c, err
	}
	defer f.Close()
	if err = decodeBoundedJSON(f, &c, catalogLimit); err != nil {
		return c, err
	}
	if c.Source != catalogURL || c.FetchedAt.IsZero() || c.FetchedAt.After(time.Now().Add(time.Minute)) || len(c.Providers) == 0 {
		return c, errors.New("invalid catalogue cache")
	}
	return c, nil
}

// Exact official routes only: a proxy's upstream price need not be its retail price.
func catalogProviderID(cfg Config) string {
	switch cfg.Provider {
	case "openai", "openai-archive":
		if strings.TrimRight(cfg.BaseURL, "/") == "https://api.openai.com/v1" {
			return "openai"
		}
	case "anthropic":
		if strings.TrimRight(cfg.BaseURL, "/") == "https://api.anthropic.com/v1" {
			return "anthropic"
		}
	case "xai":
		if strings.TrimRight(cfg.BaseURL, "/") == "https://api.x.ai/v1" {
			return "xai"
		}
	case "digitalocean":
		if strings.TrimRight(cfg.BaseURL, "/") == "https://inference.do-ai.run/v1" {
			return "digitalocean"
		}
	}
	return ""
}

// Do not infer omitted rates, or flatten conditional pricing into a single rate.
func catalogRates(m catalogModel) (TokenRates, bool) {
	var r TokenRates
	for k := range m.Cost {
		switch k {
		case "input", "output", "cache_read", "cache_write":
		default:
			return r, false
		}
	}
	for _, v := range []struct {
		k string
		p *float64
	}{{"input", &r.Input}, {"output", &r.Output}, {"cache_read", &r.CacheRead}, {"cache_write", &r.CacheWrite}} {
		raw, ok := m.Cost[v.k]
		if !ok || string(raw) == "null" || json.Unmarshal(raw, v.p) != nil {
			return r, false
		}
	}
	return r, r.valid()
}
func (c modelCatalog) rates(cfg Config) (TokenRates, bool) {
	if !catalogFresh(c) {
		return TokenRates{}, false
	}
	id := catalogProviderID(cfg)
	if id == "" {
		return TokenRates{}, false
	}
	m, ok := c.Providers[id].Models[cfg.Model]
	if !ok {
		return TokenRates{}, false
	}
	if !m.textCapable() {
		return TokenRates{}, false
	}
	return catalogRates(m)
}

type discoveredModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	MaxInput    int    `json:"max_input_tokens,omitempty"`
	MaxOutput   int    `json:"max_tokens,omitempty"`
	MaxModelLen int    `json:"max_model_len,omitempty"`
}

func discoverModels(ctx context.Context, cfg Config, client *http.Client) ([]discoveredModel, error) {
	if err := validateProviderRouting(cfg); err != nil {
		return nil, err
	}
	if cfg.Provider == "multipart" {
		return nil, errors.New("multipart has no model discovery contract")
	}
	headers := http.Header{}
	if cfg.APIKeyEnv != "" {
		key := os.Getenv(cfg.APIKeyEnv)
		if key == "" {
			return nil, fmt.Errorf("missing %s", cfg.APIKeyEnv)
		}
		if cfg.Provider == "anthropic" {
			headers.Set("x-api-key", key)
		} else {
			headers.Set("Authorization", "Bearer "+key)
		}
	}
	if cfg.Provider == "anthropic" {
		headers.Set("anthropic-version", "2023-06-01")
	}
	base := strings.TrimRight(cfg.BaseURL, "/") + "/models"
	cursor := ""
	seen := map[string]bool{}
	var result []discoveredModel
	for i := 0; i < 100; i++ {
		endpoint := base
		if cfg.Provider == "anthropic" {
			q := url.Values{"limit": {"100"}}
			if cursor != "" {
				q.Set("after_id", cursor)
			}
			endpoint += "?" + q.Encode()
		}
		var page struct {
			Data    []discoveredModel `json:"data"`
			HasMore bool              `json:"has_more"`
			LastID  string            `json:"last_id"`
		}
		if err := catalogGET(ctx, client, endpoint, headers, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			return nil, errors.New("model endpoint did not return a data array")
		}
		for _, m := range page.Data {
			if !validCatalogModelID(m.ID) {
				return nil, errors.New("invalid model ID")
			}
			if !seen[m.ID] {
				seen[m.ID] = true
				result = append(result, m)
			}
		}
		if !page.HasMore {
			sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
			return result, nil
		}
		if cfg.Provider != "anthropic" || page.LastID == "" || page.LastID == cursor {
			return nil, errors.New("unsupported or invalid model pagination")
		}
		cursor = page.LastID
	}
	return nil, errors.New("model pagination limit exceeded")
}
func runCatalog(args []string, w io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(w, "Usage: pipkin models refresh | list [--provider ID] [--search TEXT] [--json] | discover [--provider ID | --profile NAME] [--json] | connect-strata --name NAME [--base-url URL] [--model ID] [--key-env ENV] | price --provider ID --model ID | add-profile [--provider ID | --profile NAME | --from-current] --model ID --name NAME")
		return nil
	}
	if args[0] == "connect-strata" {
		return runStrataConnect(args[1:], w)
	}
	f := flag.NewFlagSet("models "+args[0], flag.ContinueOnError)
	f.SetOutput(w)
	provider := f.String("provider", "", "catalogue provider ID")
	search := f.String("search", "", "filter by model name or ID")
	model := f.String("model", "", "exact model ID")
	profile := f.String("profile", "", "configured provider profile")
	asJSON := f.Bool("json", false, "emit machine-readable JSON")
	name := f.String("name", "", "new provider profile name")
	fromCurrent := f.Bool("from-current", false, "verify ID on the currently configured endpoint")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	emit := func(v any) error { e := json.NewEncoder(w); e.SetIndent("", "  "); return e.Encode(v) }
	switch args[0] {
	case "refresh":
		c, e := refreshCatalog(ctx, providerHTTP, catalogURL, catalogPath())
		if e != nil {
			return e
		}
		n := 0
		for _, p := range c.Providers {
			n += len(p.Models)
		}
		fmt.Fprintf(w, "Refreshed %d models across %d providers at %s\n", n, len(c.Providers), c.FetchedAt.Format(time.RFC3339))
		return nil
	case "discover":
		cfg, err := catalogDiscoveryConfig(*provider, *profile)
		if err != nil {
			return err
		}
		m, e := discoverModels(ctx, cfg, providerHTTP)
		if e != nil {
			return e
		}
		if *asJSON {
			return emit(m)
		}
		for _, v := range m {
			fmt.Fprintln(w, v.ID)
		}
		return nil
	case "list", "price", "add-profile":
		if args[0] == "add-profile" && (*profile != "" || *fromCurrent) {
			if *provider != "" || (*profile != "" && *fromCurrent) {
				return errors.New("choose a catalogue provider, a named profile, or --from-current")
			}
			if err := addDiscoveredProfile(ctx, *profile, *model, *name); err != nil {
				return err
			}
			fmt.Fprintf(w, "Created verified endpoint profile %q\n", *name)
			return nil
		}
		c, e := readCatalog(catalogPath())
		if e != nil {
			return fmt.Errorf("read catalogue: %w; run pipkin models refresh", e)
		}
		if args[0] == "add-profile" {
			if err := addPublishedProfile(c, *provider, *model, *name); err != nil {
				return err
			}
			fmt.Fprintf(w, "Created profile %q; use pipkin --provider-profile %s or select it in Models.\n", *name, *name)
			return nil
		}
		if args[0] == "price" {
			m, ok := c.Providers[*provider].Models[*model]
			if !ok {
				return errors.New("exact provider/model not found")
			}
			r, eligible := catalogRates(m)
			return emit(struct {
				Source         string                     `json:"source"`
				FetchedAt      time.Time                  `json:"fetched_at"`
				Cost           map[string]json.RawMessage `json:"published_cost"`
				BudgetEligible bool                       `json:"budget_eligible"`
				Rates          *TokenRates                `json:"rates,omitempty"`
			}{c.Source, c.FetchedAt, m.Cost, eligible && m.textCapable() && catalogFresh(c) && func() bool { _, ok := officialCatalogRoute(*provider); return ok }(), func() *TokenRates {
				if eligible {
					return &r
				}
				return nil
			}()})
		}
		rows := catalogRows(c, *provider, *search)
		if *asJSON {
			return emit(struct {
				Source    string       `json:"source"`
				FetchedAt time.Time    `json:"fetched_at"`
				Models    []catalogRow `json:"models"`
			}{c.Source, c.FetchedAt, rows})
		}
		fmt.Fprintf(w, "Published catalogue: %s (fetched %s; USD/1M tokens; not account availability)\n", c.Source, c.FetchedAt.Format(time.RFC3339))
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "PROVIDER\tMODEL\tCONTEXT\tOUTPUT\tINPUT $\tOUTPUT $\tCACHE READ $\tCACHE WRITE $")
		for _, r := range rows {
			fmt.Fprintf(tw, "%q\t%q\t%d\t%d\t%s\t%s\t%s\t%s\n", r.Provider, r.Model, r.Metadata.Limit.Context, r.Metadata.Limit.Output, r.InputPrice, r.OutputPrice, r.CacheReadPrice, r.CacheWritePrice)
		}
		return tw.Flush()
	default:
		return errors.New("unknown models command; run pipkin models --help")
	}
}
