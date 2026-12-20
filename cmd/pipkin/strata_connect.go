package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
)

// Connect only to the explicitly selected endpoint. Do not install executables,
// download weights, launch processes or silently select among multiple models.
func runStrataConnect(args []string, w io.Writer) error {
	f := flag.NewFlagSet("models connect-strata", flag.ContinueOnError)
	f.SetOutput(w)
	name := f.String("name", "strata-local", "new profile name")
	base := f.String("base-url", localProviderBase("strata"), "Strata API base URL")
	model := f.String("model", "", "exact advertised model ID (optional when only one is available)")
	keyEnv := f.String("key-env", "", "environment variable containing the server API key")
	contextBytes := f.Int("context-bytes", 16000, "maximum text context bytes")
	outputTokens := f.Int("output-tokens", 2048, "maximum generated tokens")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || !validRemoteID(*name) || (*keyEnv != "" && !validEnvKey(*keyEnv)) || *contextBytes <= 0 || *contextBytes > 1<<28 || *outputTokens <= 0 || *outputTokens > 1<<24 {
		return errors.New("invalid Strata profile name, key environment variable, or limits")
	}
	cfg := Config{Provider: "strata", BaseURL: strings.TrimRight(strings.TrimSpace(*base), "/"), APIKeyEnv: *keyEnv}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	models, err := discoverModels(ctx, cfg, providerHTTP)
	if err != nil {
		return fmt.Errorf("cannot discover Strata models; start the server and check its URL/key: %w", err)
	}
	if *model == "" {
		if len(models) != 1 {
			for _, m := range models {
				fmt.Fprintf(w, "Available model: %q\n", m.ID)
			}
			return fmt.Errorf("Strata returned %d models; select an exact ID with --model", len(models))
		}
		*model = models[0].ID
	}
	for _, m := range models {
		if m.ID != *model {
			continue
		}
		p := ProviderProfile{Provider: cfg.Provider, BaseURL: cfg.BaseURL, APIKeyEnv: cfg.APIKeyEnv, Model: m.ID, MaxContextBytes: *contextBytes, MaxOutputTokens: *outputTokens}
		if m.MaxOutput > 0 {
			p.MaxOutputTokens = min(p.MaxOutputTokens, m.MaxOutput)
		}
		if err := addNamedProviderProfile(*name, p); err != nil {
			return err
		}
		fmt.Fprintf(w, "Created Strata profile %q for %s. Select it with pipkin --provider-profile %s or in Settings.\n", *name, safeDisplayLine(m.ID), *name)
		return nil
	}
	return fmt.Errorf("model %q is not advertised by the Strata endpoint", *model)
}
