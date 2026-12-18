package main

import (
	"fmt"
	"net/url"
	"strings"
)

// Reject known hosted API mismatches without restricting custom gateways.
func validateProviderRouting(c Config) error {
	if err := validateRetentionConfig(c); err != nil {
		return err
	}
	if err := validateAPIURL(c.BaseURL); err != nil {
		return err
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid provider base URL; check PIPKIN_BASE_URL")
	}
	host := strings.ToLower(u.Hostname())
	if host == "api.openai.com" || host == "api.anthropic.com" || host == "api.x.ai" || host == "inference.do-ai.run" {
		if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") || strings.TrimRight(u.Path, "/") != "/v1" {
			return fmt.Errorf("official hosted provider requires its HTTPS /v1 endpoint: %s", host)
		}
	}
	if host == "inference.do-ai.run" && c.Provider != "digitalocean" {
		return fmt.Errorf("provider %q conflicts with DigitalOcean endpoint", c.Provider)
	}
	if host == "api.x.ai" && (c.APIKeyEnv == "OPENAI_API_KEY" || c.APIKeyEnv == "ANTHROPIC_API_KEY" || strings.HasPrefix(strings.ToLower(c.Model), "gpt-") || strings.HasPrefix(strings.ToLower(c.Model), "claude-")) {
		return fmt.Errorf("xAI configuration contains another hosted provider's settings")
	}

	openai := c.Provider == "openai" || c.Provider == "openai-archive" || c.Provider == "multipart"
	if (host == "api.openai.com" && !openai) || (host == "api.anthropic.com" && c.Provider != "anthropic") || (host == "api.x.ai" && c.Provider != "xai") {
		return fmt.Errorf("provider %q conflicts with endpoint %s; remove stale PIPKIN_BASE_URL or correct the provider profile", c.Provider, host)
	}
	model := strings.ToLower(c.Model)
	if host == "api.anthropic.com" {
		if strings.TrimRight(u.Path, "/") != "/v1" {
			return fmt.Errorf("Anthropic base URL must end in /v1 (Pipkin adds /messages)")
		}
		if c.APIKeyEnv == "OPENAI_API_KEY" || c.APIKeyEnv == "XAI_API_KEY" || strings.HasPrefix(model, "gpt-") {
			return fmt.Errorf("Anthropic configuration contains OpenAI/xAI settings; remove stale PIPKIN_MODEL and PIPKIN_API_KEY_ENV")
		}
	}
	if host == "api.openai.com" && (c.APIKeyEnv == "ANTHROPIC_API_KEY" || c.APIKeyEnv == "XAI_API_KEY" || strings.HasPrefix(model, "claude-")) {
		return fmt.Errorf("OpenAI configuration contains Anthropic/xAI settings; remove stale PIPKIN_MODEL and PIPKIN_API_KEY_ENV")
	}
	return nil
}
