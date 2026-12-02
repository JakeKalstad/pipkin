# Models, budgets and experiments

## Discover models

Build/install as usual (`make build`, or `make install-local`). In the web interface open **Models**, or in the terminal press `m`, then `c` for the cached public catalogue. The web page can refresh, filter, create a named profile and discover IDs from an existing provider endpoint. Creating a profile does not change the default configuration; select it when sending a delivery. The TUI creates and selects a direct-provider profile after confirmation.

```sh
pipkin models refresh
pipkin models list --provider anthropic
pipkin models list --search qwen --json
pipkin models discover --provider anthropic
pipkin models discover --profile local
pipkin models price --provider anthropic --model YOUR_EXACT_MODEL_ID
pipkin models add-profile --provider anthropic --model YOUR_EXACT_MODEL_ID --name experiment-a
pipkin models add-profile --provider openai --model YOUR_EXACT_MODEL_ID --name experiment-b
# Alternatively verify a model on a configured local/custom endpoint:
pipkin models add-profile --profile local --model YOUR_SERVED_ID --name local-test
pipkin --provider-profile experiment-a .
```

The public feed (`https://models.dev/api.json?type=all`) is a community-maintained compatibility catalogue. It lists models beyond Pipkin's supported inference transports; not all models are chat models. Live discovery uses only the endpoint and credential configured for that provider/profile and sends no source files. It does not test chat compatibility or account billing. Catalogue metadata does not supply executable URLs or credential names. Cache is local to the config directory (`model-catalog.json`, mode 0600) and refresh is explicit; offline listing continues to work. Public entries may be stale or omit prices/capabilities. Context byte ceilings are conservative, not provider-specific tokenizers.

## Cumulative limits and pricing

Merge these fields into your existing `~/.config/pipkin/config.json` (or use Profiles in the web UI):

```json
{"workflow_budget":{"max_tokens":100000,"max_cost_micros":5000000,"max_calls":8}}
```

Zero limits mean unlimited; monetary units are USD micros (1,000,000 = $1). Limits cover a delivery's model calls, including format retries and agentic stages. Budgeted deliveries use text edits instead of hosted archive execution. The ledger reserves the serialized input size plus framing and configured output ceiling before each call, and reconciles using reported usage. Missing usage or usage beyond reservation stops the workflow; this is not a provider-side hard billing cap. Costs are estimates, not invoices. Free prompts and other non-delivery operations are not covered by this workflow budget.

For exact, explicitly verified pricing, set `token_prices` by `provider/model` with all four rates in USD per million tokens (`input`, `output`, `cache_read`, `cache_write`). Zero is permitted only when the operator explicitly supplies it; use a conservative rate where a provider charges conditional rates. A local model is not necessarily free; choose rates that reflect your own compute cost policy.

To opt in to published **estimates** instead, set `PIPKIN_TRUST_CATALOG_PRICES=1` in your trusted home `.env`. Refresh at least daily. Only exact matches on supported official routes with all four numeric flat rates qualify; absent/conditional fields, stale prices, custom endpoints and local models require explicit overrides. Manual rates win. The compatibility feed may itself omit TTL, service tier, reasoning or other pricing conditions; validate against the official rate card before using it for a strict spending policy. Request-based charges, taxes, discounts and inference infrastructure are not represented by the token ledger. A/B reports include the rate values and source used for each priced call. No API credential is sent to the public catalogue service.

## Multi-model agentic workflow

Create provider profiles using the commands above. Merge an agent profile such as this into config:

```json
{"agent_profiles":{"builtin":{"runner":"builtin","review_passes":1,"stage_providers":{"draft":"experiment-a","review":"experiment-b"}}}}
```

Use a project preset or a named LangGraph profile for planning and verification stages; stage names can differ by profile. The Profiles UI shows the active stages. `stage_providers` maps exact stage names or stage kinds to existing provider profile names. All stages share one workflow budget; model responses cannot select routes. Existing stage-specific ceilings are preserved. For a single model, omit stage routing. Profile selection remains available from the CLI, TUI and web delivery form.

## A/B test

Use `examples/benchmarks/experiment.json` as a minimal reproducible example. Create `experiment-a` and `experiment-b` profiles as above; optionally use a monetary limit once rates are verified. Run from the checkout:

```sh
pipkin benchmark --spec examples/benchmarks/experiment.json
pipkin benchmark --spec examples/benchmarks/experiment.json --confirm-send
pipkin benchmark --report /path/to/experiment/report.json
```

First command is a dry run (no inference). The second explicitly authorizes sending selected fixture files and prompts to all arms. Relative paths in the spec are relative to the spec file. The same frozen input and prompt are used for each arm; seeded trial order reduces ordering bias but does not guarantee deterministic provider outputs. Each arm may specify `agent_profile` to compare stage strategies instead of just individual models. The bundled example uses single-pass edits (`agentic:false`). Set `agentic:true` and assign different agent profiles to compare stage-routing strategies. If both arms use identical stage routes, they may execute identical models despite different base provider profiles. Expected content is stored locally in the private report, not included in prompts. Exact-output checks are intentionally simple; they do not execute generated code or prove semantic correctness. Quality, cache hits, missing usage/prices, latency, retries and estimated cost are reported separately. Runs are saved after each result. No benchmark output is applied to the original workspace. Reports and snapshots can contain private source, prompts and output; keep them local.

## Supply-chain checks

Run `make dependency-lock` with an approved `pip-compile` installed on the target platform, then `make dependency-audit` with `govulncheck`, `pip-audit`, and npm available. Locks are platform-specific; review and commit them before using `pip install --require-hashes -r locks/requirements-...lock`. CUDA PyTorch is selected and installed separately for the target driver/runtime; verify its distribution and audit that actual environment as well. For container images, pin reviewed digests and scan built images with your approved scanner. These commands do not certify security, install scanners automatically, or invent dependency versions. A missing lock or scanner fails the audit. See `scripts/dependency-security.sh`.
