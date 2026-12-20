package main

import (
	"net/http"
	"time"
)

const strataRequestTimeout = 30 * time.Minute
const strataWorkflowTimeout = 60 * time.Minute

func localProviderBase(provider string) string {
	switch provider {
	case "vllm":
		return "http://127.0.0.1:8000/v1"
	case "strata":
		return "http://127.0.0.1:8080/v1"
	default:
		return ""
	}
}

func isLocalProvider(provider string) bool {
	return localProviderBase(provider) != ""
}

// Hybrid memory inference can spend substantially longer on prefill and
// generation. Keep bounded deadlines, without changing hosted or vLLM defaults.
func inferenceTimeout(cfg Config, fallback time.Duration) time.Duration {
	if cfg.Provider == "strata" && fallback < strataRequestTimeout {
		return strataRequestTimeout
	}
	return fallback
}

func workflowInferenceTimeout(cfg Config, agent AgentProfile, fallback time.Duration) time.Duration {
	if fallback >= strataWorkflowTimeout {
		return fallback
	}
	if cfg.Provider == "strata" {
		return strataWorkflowTimeout
	}
	for _, name := range agent.StageProviders {
		if cfg.ProviderProfiles[name].Provider == "strata" {
			return strataWorkflowTimeout
		}
	}
	return fallback
}

// Preserve transport and redirect protections, including the process-wide
// retention policy. Do not mutate the shared client when selecting a provider.
func textProviderHTTP(cfg Config) *http.Client {
	if cfg.Provider != "strata" {
		return providerHTTP
	}
	client := *providerHTTP
	client.Timeout = inferenceTimeout(cfg, client.Timeout)
	return &client
}
