package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

type catalogWebView struct {
	Providers                                                  []string
	Provider, Search, SelectedModel, Fetched, DiscoveryProfile string
	Rows                                                       []catalogRow
	Total, Page, Prev, Next                                    int
	Cached, Fresh, Trusted, DiscoveryRan                       bool
	Discovered                                                 []discoveredModel
}

func populateCatalogView(v *catalogWebView) error {
	c, e := readCatalog(catalogPath())
	if e != nil {
		return e
	}
	v.Cached = true
	v.Fresh = catalogFresh(c)
	v.Fetched = c.FetchedAt.Format(time.RFC3339)
	v.Trusted = os.Getenv("PIPKIN_TRUST_CATALOG_PRICES") == "1"
	for p := range c.Providers {
		v.Providers = append(v.Providers, p)
	}
	sort.Strings(v.Providers)
	rows := catalogRows(c, v.Provider, v.Search)
	v.Total = len(rows)
	const pageSize = 50
	v.Page = max(1, min(v.Page, max(1, (len(rows)+pageSize-1)/pageSize)))
	start := (v.Page - 1) * pageSize
	end := min(start+pageSize, len(rows))
	v.Rows = rows[start:end]
	if v.Page > 1 {
		v.Prev = v.Page - 1
	}
	if end < len(rows) {
		v.Next = v.Page + 1
	}
	return nil
}
func catalogWebHandler(root string, render func(http.ResponseWriter, webPage), protected func(http.ResponseWriter, *http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		p, _ := strconv.Atoi(query.Get("page"))
		v := &catalogWebView{Provider: query.Get("provider"), Search: query.Get("q"), SelectedModel: query.Get("model"), Page: p}
		page := webPage{Title: "Models", Root: root, Catalog: v}
		if r.Method != http.MethodGet {
			if !protected(w, r) {
				return
			}
			v.Provider = r.PostForm.Get("provider")
			v.Search = r.PostForm.Get("q")
			v.SelectedModel = r.PostForm.Get("model")
			ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			defer cancel()
			var e error
			switch r.PostForm.Get("action") {
			case "refresh":
				_, e = refreshCatalog(ctx, providerHTTP, catalogURL, catalogPath())
				if e == nil {
					page.Notice = "Published model catalogue refreshed."
				}
			case "discover":
				v.DiscoveryProfile = r.PostForm.Get("profile")
				var cfg Config
				cfg, e = catalogDiscoveryConfig("", v.DiscoveryProfile)
				if e == nil {
					v.Discovered, e = discoverModels(ctx, cfg, providerHTTP)
				}
				v.DiscoveryRan = e == nil
				if e == nil {
					page.Notice = fmt.Sprintf("Provider returned %d model IDs. No inference request was sent.", len(v.Discovered))
				}
			case "add-profile":
				var c modelCatalog
				c, e = readCatalog(catalogPath())
				if e == nil {
					e = addPublishedProfile(c, v.Provider, v.SelectedModel, r.PostForm.Get("name"))
				}
				if e == nil {
					page.Notice = "Provider profile created. Select it under Profiles or when sending a delivery."
				}
			case "add-discovered-profile":
				v.DiscoveryProfile = r.PostForm.Get("profile")
				e = addDiscoveredProfile(ctx, v.DiscoveryProfile, r.PostForm.Get("model"), r.PostForm.Get("name"))
				if e == nil {
					page.Notice = "Verified model profile created."
				}
			default:
				e = errors.New("unknown catalogue action")
			}
			if e != nil {
				page.Error = e.Error()
				page.HTTPStatus = http.StatusUnprocessableEntity
			}
		}
		if len(v.Provider) > 1024 || len(v.Search) > 1024 || len(v.SelectedModel) > 1024 {
			http.Error(w, "catalogue filter too long", http.StatusBadRequest)
			return
		}
		if e := populateCatalogView(v); e != nil && page.Error == "" {
			if os.IsNotExist(e) {
				if page.Notice == "" {
					page.Notice = "No published catalogue cached. Refresh to browse public model metadata."
				}
			} else {
				page.Error = e.Error()
			}
		}
		render(w, page)
	}
}
func addDiscoveredProfile(ctx context.Context, profile, model, name string) error {
	if !validRemoteID(name) || !validCatalogModelID(model) {
		return errors.New("valid model ID and new profile name required")
	}
	cfg, e := catalogDiscoveryConfig("", profile)
	if e != nil {
		return e
	}
	models, e := discoverModels(ctx, cfg, providerHTTP)
	if e != nil {
		return e
	}
	for _, m := range models {
		if m.ID != model {
			continue
		}
		p := ProviderProfile{Provider: cfg.Provider, BaseURL: cfg.BaseURL, APIKeyEnv: cfg.APIKeyEnv, Model: model, MaxContextBytes: cfg.MaxContextBytes, MaxOutputTokens: cfg.MaxOutputTokens, FreePromptTools: cfg.FreePromptTools, SystemPrompt: cfg.SystemPrompt}
		if m.MaxOutput > 0 && (p.MaxOutputTokens <= 0 || p.MaxOutputTokens > m.MaxOutput) {
			p.MaxOutputTokens = m.MaxOutput
		}
		if p.MaxOutputTokens <= 0 {
			p.MaxOutputTokens = 8192
		}
		if m.MaxModelLen > 0 {
			p.MaxContextBytes = min(p.MaxContextBytes, m.MaxModelLen)
		}
		if m.MaxInput > 0 {
			p.MaxContextBytes = min(p.MaxContextBytes, m.MaxInput)
		}
		// Remote model lists can contain embeddings and other non-chat models. The user chooses an ID; discovery is not a compatibility test.
		return addNamedProviderProfile(name, p)
	}
	return fmt.Errorf("model %q is not in the selected endpoint's catalogue", strings.TrimSpace(model))
}
