package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

type catalogRow struct {
	Provider        string       `json:"provider"`
	Model           string       `json:"model"`
	Metadata        catalogModel `json:"metadata"`
	InputPrice      string       `json:"input_price_display"`
	OutputPrice     string       `json:"output_price_display"`
	CacheReadPrice  string       `json:"cache_read_price_display"`
	CacheWritePrice string       `json:"cache_write_price_display"`
	CanAdd          bool         `json:"can_add_profile"`
	FlatRates       bool         `json:"complete_flat_rates"`
}

func displayCatalogPrice(m catalogModel, key string) string {
	var price *float64
	if json.Unmarshal(m.Cost[key], &price) != nil || price == nil || *price < 0 {
		return "—"
	}
	return fmt.Sprintf("%g", *price)
}
func catalogRows(c modelCatalog, provider, search string) []catalogRow {
	rows := make([]catalogRow, 0)
	search = strings.ToLower(search)
	for p, v := range c.Providers {
		if provider != "" && p != provider {
			continue
		}
		for id, m := range v.Models {
			if !strings.Contains(strings.ToLower(p+" "+id+" "+m.Name), search) {
				continue
			}
			_, supported := officialCatalogRoute(p)
			_, flat := catalogRates(m)
			rows = append(rows, catalogRow{p, id, m, displayCatalogPrice(m, "input"), displayCatalogPrice(m, "output"), displayCatalogPrice(m, "cache_read"), displayCatalogPrice(m, "cache_write"), supported && m.textCapable() && validCatalogModelID(id), flat})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Provider == rows[j].Provider {
			return rows[i].Model < rows[j].Model
		}
		return rows[i].Provider < rows[j].Provider
	})
	return rows
}
func (m catalogModel) textCapable() bool {
	var mods struct{ Input, Output []string }
	if json.Unmarshal(m.Modalities, &mods) != nil {
		return false
	}
	has := func(xs []string) bool {
		for _, x := range xs {
			if x == "text" {
				return true
			}
		}
		return false
	}
	return has(mods.Input) && has(mods.Output) && m.Status != "deprecated" && m.Status != "retired"
}
func validCatalogModelID(s string) bool {
	return strings.TrimSpace(s) == s && len(s) > 0 && len(s) <= 1024 && strings.IndexFunc(s, unicode.IsControl) == -1
}
func officialCatalogRoute(provider string) (ProviderProfile, bool) {
	switch provider {
	case "openai":
		return ProviderProfile{Provider: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"}, true
	case "anthropic":
		return ProviderProfile{Provider: "anthropic", BaseURL: "https://api.anthropic.com/v1", APIKeyEnv: "ANTHROPIC_API_KEY"}, true
	case "xai":
		return ProviderProfile{Provider: "xai", BaseURL: "https://api.x.ai/v1", APIKeyEnv: "XAI_API_KEY"}, true
	case "digitalocean":
		return ProviderProfile{Provider: "digitalocean", BaseURL: "https://inference.do-ai.run/v1", APIKeyEnv: "DIGITALOCEAN_INFERENCE_KEY"}, true
	}
	return ProviderProfile{}, false
}
func addPublishedProfile(c modelCatalog, provider, model, name string) error {
	p, ok := officialCatalogRoute(provider)
	if !ok {
		return errors.New("catalogue provider is not a supported direct Pipkin transport")
	}
	m, ok := c.Providers[provider].Models[model]
	if !ok || !m.textCapable() || !validCatalogModelID(model) {
		return errors.New("model not found or not advertised as an active text-to-text model")
	}
	p.Model = model
	if m.Limit.Output > 0 {
		p.MaxOutputTokens = min(8192, m.Limit.Output)
	}
	if m.Limit.Context > 0 {
		p.MaxContextBytes = min(160000, m.Limit.Context)
	}
	return addNamedProviderProfile(name, p)
}

// This is an explicit additive config operation, not an implicit selection.
// Keep arbitrary existing config fields and do not overwrite a named profile.
func addNamedProviderProfile(name string, p ProviderProfile) error {
	if !validRemoteID(name) {
		return errors.New("profile name must be 1–256 letters, digits, dots, underscores or hyphens")
	}
	if !validCatalogModelID(p.Model) {
		return errors.New("invalid model ID")
	}
	if err := validateProviderRouting(Config{Provider: p.Provider, BaseURL: p.BaseURL, Model: p.Model, APIKeyEnv: p.APIKeyEnv}); err != nil {
		return err
	}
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
		var settings profileSettings
		if e = json.Unmarshal(raw, &settings); e != nil {
			return e
		}
		if settings.ProviderProfiles == nil {
			settings.ProviderProfiles = map[string]ProviderProfile{}
		}
		if _, ok := settings.ProviderProfiles[name]; ok {
			return fmt.Errorf("profile %q already exists; choose another name", name)
		}
		settings.ProviderProfiles[name] = p
		if e = validateProfileSettings(settings); e != nil {
			return e
		}
		var merged map[string]json.RawMessage
		if e = json.Unmarshal(raw, &merged); e != nil {
			return e
		}
		if merged == nil {
			merged = map[string]json.RawMessage{}
		}
		b, e := json.Marshal(settings.ProviderProfiles)
		if e != nil {
			return e
		}
		merged["provider_profiles"] = b
		b, e = json.MarshalIndent(merged, "", "  ")
		if e != nil {
			return e
		}
		if len(b)+1 > maxProfileConfigBytes {
			return errors.New("config exceeds maximum size")
		}
		return atomicFile(path, append(b, '\n'), 0600)
	})
}
func catalogDiscoveryConfig(provider, profile string) (Config, error) {
	if provider == "" {
		cfg := loadProviderConfig(profile)
		return cfg, cfg.configError
	}
	if profile != "" {
		return Config{}, errors.New("choose --provider or --profile, not both")
	}
	if provider == "strata" {
		return Config{Provider: provider, BaseURL: localProviderBase(provider)}, nil
	}
	p, ok := officialCatalogRoute(provider)
	if !ok {
		return Config{}, errors.New("use a configured profile or current environment for local/custom providers")
	}
	return Config{Provider: p.Provider, BaseURL: p.BaseURL, APIKeyEnv: p.APIKeyEnv}, nil
}
func catalogFresh(c modelCatalog) bool {
	return !c.FetchedAt.IsZero() && !c.FetchedAt.After(time.Now()) && time.Since(c.FetchedAt) <= catalogMaxAge
}
