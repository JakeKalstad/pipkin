package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"
)

// Rates are supplied by the operator in USD per million tokens, not a built-in
// price catalogue. Explicit zero prices are allowed for genuinely free models.
type TokenRates struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

func (r *TokenRates) UnmarshalJSON(data []byte) error {
	var v struct {
		Input, Output *float64
		CacheRead     *float64 `json:"cache_read"`
		CacheWrite    *float64 `json:"cache_write"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v.Input == nil || v.Output == nil || v.CacheRead == nil || v.CacheWrite == nil {
		return errors.New("token prices require input, output, cache_read, cache_write (explicit zero allowed)")
	}
	*r = TokenRates{*v.Input, *v.Output, *v.CacheRead, *v.CacheWrite}
	if !r.valid() {
		return errors.New("invalid token prices")
	}
	return nil
}

type WorkflowBudget struct {
	MaxTokens     int64 `json:"max_tokens,omitempty"`
	MaxCostMicros int64 `json:"max_cost_micros,omitempty"`
	MaxCalls      int   `json:"max_calls,omitempty"`
}

func (b WorkflowBudget) enabled() bool {
	return b.MaxTokens != 0 || b.MaxCostMicros != 0 || b.MaxCalls != 0
}
func (b WorkflowBudget) validate() error {
	if b.MaxTokens < 0 || b.MaxCostMicros < 0 || b.MaxCalls < 0 {
		return errors.New("workflow budget limits must be nonnegative")
	}
	return nil
}
func (r TokenRates) valid() bool {
	for _, v := range []float64{r.Input, r.Output, r.CacheRead, r.CacheWrite} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e6 {
			return false
		}
	}
	return true
}
func costMicros(r TokenRates, input, output, read, write int64) int64 {
	return int64(math.Ceil(float64(input-read-write)*r.Input + float64(output)*r.Output + float64(read)*r.CacheRead + float64(write)*r.CacheWrite))
}
func ratesFor(cfg Config) (TokenRates, bool) {
	r, ok := cfg.TokenPrices[cfg.Provider+"/"+cfg.Model]
	if ok {
		return r, r.valid()
	}
	if cfg.catalog != nil {
		return cfg.catalog.rates(cfg)
	}
	return TokenRates{}, false
}

type ModelCallMetric struct {
	Stage            string      `json:"stage"`
	Operation        string      `json:"operation"`
	Provider         string      `json:"provider"`
	Model            string      `json:"model"`
	Profile          string      `json:"profile,omitempty"`
	InputTokens      int64       `json:"input_tokens"`
	OutputTokens     int64       `json:"output_tokens"`
	CacheReadTokens  int64       `json:"cache_read_tokens"`
	CacheWriteTokens int64       `json:"cache_write_tokens"`
	UsageKnown       bool        `json:"usage_known"`
	CacheUsageKnown  bool        `json:"cache_usage_known"`
	ResponseModel    string      `json:"response_model,omitempty"`
	Rates            *TokenRates `json:"token_prices_usd_per_million,omitempty"`
	PriceSource      string      `json:"price_source,omitempty"`
	PriceFetchedAt   string      `json:"price_fetched_at,omitempty"`
	RetryReason      string      `json:"retry_reason,omitempty"`
	RejectedOutput   bool        `json:"rejected_output,omitempty"`
	CostMicros       *int64      `json:"estimated_token_cost_micros,omitempty"`
	DurationMS       int64       `json:"duration_ms"`
	Failed           bool        `json:"failed"`
	Retry            bool        `json:"retry"`
}
type BudgetState struct {
	Limits             WorkflowBudget `json:"limits"`
	ReservedTokens     int64          `json:"unreconciled_reserved_tokens"`
	ReservedCostMicros int64          `json:"unreconciled_reserved_cost_micros"`
	StopReason         string         `json:"stop_reason,omitempty"`
}
type retryCallKey struct{}
type modelResponseDetails struct {
	model      string
	cacheKnown bool
}

func recordModelResponse(job *WorkflowJob, model string, cacheKnown bool) {
	if job != nil {
		job.responseDetails = modelResponseDetails{model, cacheKnown}
	}
}
func markRejectedOutput(job *WorkflowJob) {
	if job != nil && len(job.ModelCalls) > 0 {
		job.ModelCalls[len(job.ModelCalls)-1].RejectedOutput = true
	}
}

type callCheckpointKey struct{}

func (j *WorkflowJob) budgetTotals() (tokens, cost int64) {
	for _, c := range j.ModelCalls {
		tokens += c.InputTokens + c.OutputTokens
		if c.CostMicros != nil {
			cost += *c.CostMicros
		}
	}
	return
}
func (j *WorkflowJob) budgetStop(reason string) error {
	j.Budget.StopReason = reason
	return fmt.Errorf("workflow budget: %s", reason)
}

// This is a conservative admission estimate for text requests, not an exact
// provider tokenizer. Provider-side hidden framing is not under our control.
// Reserve serialized bytes plus framing allowance and the full output ceiling.
func admitTextCall(ctx context.Context, cfg Config, job *WorkflowJob, inputBytes int) error {
	if job == nil || job.Budget == nil {
		return nil
	}
	b := job.Budget
	if b.StopReason != "" {
		return fmt.Errorf("workflow budget: %s", b.StopReason)
	}
	if b.ReservedTokens != 0 {
		return job.budgetStop("prior request usage is unknown")
	}
	if b.Limits.MaxCalls > 0 && len(job.ModelCalls) >= b.Limits.MaxCalls {
		return job.budgetStop("call limit reached")
	}
	if cfg.MaxOutputTokens <= 0 || cfg.MaxOutputTokens > 1<<24 {
		return job.budgetStop("a bounded max_output_tokens is required")
	}
	estimatedInput := int64(inputBytes) + 256
	reserve := estimatedInput + int64(cfg.MaxOutputTokens)
	used, cost := job.budgetTotals()
	if b.Limits.MaxTokens > 0 && reserve > b.Limits.MaxTokens-used {
		return job.budgetStop("insufficient tokens for next request reservation")
	}
	var reserveCost int64
	if b.Limits.MaxCostMicros > 0 {
		rates, ok := ratesFor(cfg)
		if !ok {
			return job.budgetStop("missing or invalid token prices for " + cfg.Provider + "/" + cfg.Model)
		}
		reserveCost = int64(math.Ceil(float64(estimatedInput)*math.Max(rates.Input, math.Max(rates.CacheRead, rates.CacheWrite)) + float64(cfg.MaxOutputTokens)*rates.Output))
		if reserveCost > b.Limits.MaxCostMicros-cost {
			return job.budgetStop("insufficient monetary budget for next request reservation")
		}
	}
	b.ReservedTokens = reserve
	b.ReservedCostMicros = reserveCost
	// Persist admission before transmission when the workflow has a job directory.
	if checkpoint, ok := ctx.Value(callCheckpointKey{}).(func() error); ok {
		if err := checkpoint(); err != nil {
			return job.budgetStop("cannot persist request reservation: " + err.Error())
		}
	}
	return nil
}
func finishModelCall(ctx context.Context, cfg Config, operation string, job *WorkflowJob, err *error, start time.Time, input, output, read, write int64, known bool) {
	if job == nil {
		return
	}
	stage, _ := ctx.Value(llmStageKey{}).(string)
	retryReason, _ := ctx.Value(retryCallKey{}).(string)
	retry := retryReason != ""
	c := ModelCallMetric{Stage: stage, Operation: operation, Provider: cfg.Provider, Model: cfg.Model, Profile: cfg.ProviderProfile, InputTokens: input, OutputTokens: output, CacheReadTokens: read, CacheWriteTokens: write, UsageKnown: known, DurationMS: time.Since(start).Milliseconds(), Failed: *err != nil, Retry: retry, RetryReason: retryReason, CacheUsageKnown: known && job.responseDetails.cacheKnown, ResponseModel: job.responseDetails.model}
	if known {
		if r, ok := ratesFor(cfg); ok {
			c.Rates = &r
			c.PriceSource = "operator-config"
			if _, manual := cfg.TokenPrices[cfg.Provider+"/"+cfg.Model]; !manual && cfg.catalog != nil {
				c.PriceSource = cfg.catalog.Source
				c.PriceFetchedAt = cfg.catalog.FetchedAt.Format(time.RFC3339)
			}
			v := costMicros(r, input, output, read, write)
			if !c.CacheUsageKnown && (cfg.Provider != "anthropic") {
				v = int64(math.Ceil(float64(input)*math.Max(r.Input, math.Max(r.CacheRead, r.CacheWrite)) + float64(output)*r.Output))
			}
			c.CostMicros = &v
		}
	}
	job.ModelCalls = append(job.ModelCalls, c)
	if b := job.Budget; b != nil {
		if !known {
			if e := job.budgetStop("provider did not return trustworthy usage; reservation retained"); *err == nil {
				*err = e
			}
		} else {
			reserve, reserveCost := b.ReservedTokens, b.ReservedCostMicros
			b.ReservedTokens, b.ReservedCostMicros = 0, 0
			tokens, cost := job.budgetTotals()
			if input+output > reserve || (b.Limits.MaxCostMicros > 0 && (c.CostMicros == nil || *c.CostMicros > reserveCost)) || (b.Limits.MaxTokens > 0 && tokens > b.Limits.MaxTokens) || (b.Limits.MaxCostMicros > 0 && cost > b.Limits.MaxCostMicros) {
				if e := job.budgetStop("reported usage exceeded reservation or budget"); *err == nil {
					*err = e
				}
			}
		}
	}
	job.ModelCalls[len(job.ModelCalls)-1].Failed = *err != nil
	if checkpoint, ok := ctx.Value(callCheckpointKey{}).(func() error); ok {
		if e := checkpoint(); e != nil && *err == nil {
			*err = fmt.Errorf("persist model call: %w", e)
		}
	}
}

// Resolve stage routing from the in-memory trusted configuration; never reload
// dotenv or let a model select a destination. Keep global instruction/budget caps.
func stageConfig(base Config, profile AgentProfile, stage deliveryStage) (Config, error) {
	name := profile.StageProviders[stage.Name]
	if name == "" {
		name = profile.StageProviders[stage.Kind]
	}
	if name == "" {
		return base, nil
	}
	p, ok := base.ProviderProfiles[name]
	if !ok {
		return base, fmt.Errorf("unknown stage provider profile %q", name)
	}
	c := base
	c.ProviderProfile = name
	c.Provider = p.Provider
	c.Model = p.Model
	c.BaseURL = p.BaseURL
	c.APIKeyEnv = p.APIKeyEnv
	c.FreePromptTools = nil
	if !c.supportsAgentic() || strings.TrimSpace(c.Model) == "" {
		return c, fmt.Errorf("invalid stage provider profile %q", name)
	}
	defaults := map[string][2]string{"openai": {"https://api.openai.com/v1", "OPENAI_API_KEY"}, "openai-archive": {"https://api.openai.com/v1", "OPENAI_API_KEY"}, "anthropic": {"https://api.anthropic.com/v1", "ANTHROPIC_API_KEY"}, "xai": {"https://api.x.ai/v1", "XAI_API_KEY"}, "digitalocean": {"https://inference.do-ai.run/v1", "DIGITALOCEAN_INFERENCE_KEY"}, "vllm": {localProviderBase("vllm"), ""}, "strata": {localProviderBase("strata"), ""}}
	d := defaults[c.Provider]
	if c.BaseURL == "" {
		c.BaseURL = d[0]
	}
	if c.APIKeyEnv == "" {
		c.APIKeyEnv = d[1]
	}
	if p.MaxContextBytes > 0 && (c.MaxContextBytes <= 0 || p.MaxContextBytes < c.MaxContextBytes) {
		c.MaxContextBytes = p.MaxContextBytes
	}
	if p.MaxOutputTokens > 0 && (c.MaxOutputTokens <= 0 || p.MaxOutputTokens < c.MaxOutputTokens) {
		c.MaxOutputTokens = p.MaxOutputTokens
	}
	c.explicitStageModel = true
	return c, validateProviderRouting(c)
}

// Validate route keys and destination credentials/prices before dispatch.
func validateStageRoutes(cfg Config, name string, p AgentProfile) error {
	stages := deliveryStages(name, p)
	allowed := map[string]bool{}
	for _, stage := range stages {
		if stage.Kind != "validate" {
			allowed[stage.Kind] = true
			allowed[stage.Name] = true
		}
	}
	for key, route := range p.StageProviders {
		if !allowed[key] {
			return fmt.Errorf("unknown stage routing key %q", key)
		}
		if route == "" {
			return fmt.Errorf("empty stage profile for %q", key)
		}
	}
	for _, stage := range stages {
		if stage.Kind == "validate" {
			continue
		}
		c, e := stageConfig(cfg, p, stage)
		if e != nil {
			return e
		}
		if cfg.WorkflowBudget.enabled() || len(p.StageProviders) > 0 {
			if stage.Kind == "draft" || stage.Kind == "review" || stage.Kind == "verify" {
				c, e = activeEditModel(c)
				if e != nil {
					return e
				}
			}
			if e = validateProviderRouting(c); e != nil {
				return e
			}
			if c.APIKeyEnv != "" && os.Getenv(c.APIKeyEnv) == "" {
				return fmt.Errorf("stage %s: missing %s", stage.Name, c.APIKeyEnv)
			}
			if cfg.WorkflowBudget.MaxCostMicros > 0 {
				if _, ok := ratesFor(c); !ok {
					return fmt.Errorf("stage %s: missing token prices for %s/%s", stage.Name, c.Provider, c.Model)
				}
			}
		}
	}
	return nil
}
