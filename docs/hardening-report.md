# Security, reliability and efficiency hardening

Source: `pipkin(20261202-204901).zip`. This is a focused hardening iteration, not a certification or exhaustive security review.

## Changes

- Removed the private `.env` from delivery; no credential values are reproduced. Rotate any live secrets present in the original archive and protect existing local copies.
- Project `.env` loading now requires `PIPKIN_TRUST_PROJECT_ENV=1` or an explicitly selected `PIPKIN_ENV_FILE`. Home configuration and exported-variable precedence remain supported.
- A shared outbound Go HTTP client rejects redirects, bounds request time, and prevents replay to redirected destinations. Official hosted endpoints require HTTPS and `/v1`; custom HTTP gateways remain an explicit trusted-network option. Provider response JSON, archive IDs and SSE event streams are bounded/validated.
- Local web UI validates the Host and port; adds read/header/idle bounds and security headers. Container publishing must remain loopback-only; this is not remote authentication.
- Protect common credential file names and directories even during explicit hidden selection. ZIP input is deduplicated, ordered, and limited to 10,000 entries, 8 MiB/file and 256 MiB uncompressed. File identity checks and no-follow/nonblocking opens reduce symlink/FIFO race exposure. MCP job paths reject intermediate symlinks.
- `PIPKIN_MAX_CONTEXT_BYTES` and `PIPKIN_MAX_OUTPUT_TOKENS` can impose per-request ceilings, including named profiles. Text budget checks cover snippets and hosted prompts as well as edit requests. Archive bytes are not counted as text tokens. Official OpenAI text edit requests use JSON-object mode (`PIPKIN_OPENAI_JSON_MODE=0` opts out). Existing sparse delta and context ordering are preserved.
- Updated `.env.example`, README, quickstart, and added `make hardening-check` (offline suite, Go race tests and vet).

## Verification (actual runs)

- `make check`: pass; Go suite, five extension tests, 37 Python Model Lab/distributed/Kubernetes/profile tests, five mock quickstart checks and 17 end-to-end tests.
- `go test -race ./...`: pass. `go vet ./...`: pass.
- Ten new Go regression test functions exercise redirect rejection, host validation, bounded JSON, endpoint credentials, environment trust, archive protection/deduplication, budget ceilings, JSON mode, official TLS and remote IDs, and MCP symlink rejection.
- `TestSparseArchive337Files`: pass; 1,415,977-byte original archive; 445-byte cumulative review upload, 444-byte draft response and 455-byte review response. This is a fixture transfer measurement, not a billed-token benchmark.
- Chromium normal navigation was blocked by the sandbox (`ERR_BLOCKED_BY_ADMINISTRATOR`). Render-only Chromium fallback passed ten routes each at 1440px and 390px and the compute plan preview check. HTTP integration tests passed separately.

## Limits and next steps

- No live hosted APIs, production Langfuse, GPU training/serving, real Kubernetes, remote S3 or multi-node cluster exercised. No Docker or Helm executables available in this environment. Test fixtures cannot establish live model compatibility or model quality.
- No guarantee of absolute security, optimal billed token consumption, or completion of every possible feature. Actual cache savings and JSON retry rates require measured real workloads; per-request budgets are not cumulative cost caps.
- Pipkin assumes a trusted local account, configuration, filesystem, interpreter and provider. Filename exclusions do not detect every embedded secret; custom gateways and explicit project environment opt-in must be trusted. Filesystem checks reduce races but do not form a kernel-enforced workspace sandbox. Keep web UI local, and treat proposed changes as untrusted until reviewed.
- Further work: dependency/CVE and supply-chain audit with current vulnerability data, live provider/cluster matrix, cumulative workflow token/cost caps, measured cache/retry telemetry, and comprehensive hostile-workspace testing. The existing documented training checkpoint-resume limitation remains.

## Installation

Merge the changed-files archive from the repository root, or use the complete clean source archive. No `.env` is supplied; do not delete the user's trusted local configuration. Run `make hardening-check`, then test the chosen provider with `printf '%s\n' '{"user":"Reply with OK."}' | ./pipkin --snippet`. Live calls may incur charges.
