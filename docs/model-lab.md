# Model Lab operator guide

For an isolated offline smoke test and minimal real CUDA run, see [Quickstart](../QUICKSTART.md). The web registry displays saved contracts, dataset previews, adapter manifests and active selections. Click a registry entry to inspect it; register a new name to revise an immutable entry. The schema editor accepts JSON directly. Forms suggest registered schema paths and IDs. Discover served IDs using `model-ids --base-url http://127.0.0.1:8000/v1 --confirm-send`; the web session retains the discovered list. This queries an OpenAI-compatible `/models` endpoint and does not deploy anything.

## Setup

Model Lab has two independent dependency tiers. For inference, schema validation, datasets and evaluation, install only the lightweight core (no PyTorch or CUDA):

```sh
make build
make install-model-lab-core
./pipkin model-lab doctor
./pipkin model-lab validate --schema examples/model-lab/schema.json --data examples/model-lab/examples.jsonl
```

The core installer creates `~/.config/pipkin/model-lab-core-venv`; it is discoverable from any workspace. Install a CUDA-compatible training environment separately when you need LoRA/QLoRA. Use the [official PyTorch selector](https://pytorch.org/get-started/locally/) for your driver, then install `requirements-model-lab.txt` in `.venv-model-lab` (or use `make install-model-lab` if the default PyTorch build is appropriate). The training requirements include the core requirements.

```sh
./pipkin model-lab doctor --training
```

Interpreter selection is deterministic: `PIPKIN_MODEL_LAB_PYTHON` overrides the core interpreter, and `PIPKIN_TRAIN_PYTHON` overrides training and remains a backwards-compatible core override when the former is unset. Without overrides, Pipkin discovers `.venv-model-lab-core` or `model-lab-core-venv` for core operations, then `.venv-model-lab` or `model-lab-venv`; training looks only for the training names. Discovery checks the process launch directory, standard Pipkin config directory and selected config directory, in that order for each name; otherwise it uses `python3` on PATH. Use trusted launch directories and interpreters. An explicit invalid override is reported, not silently ignored. If an older override points to a broken environment, unset it or correct its path. The interpreter runs with Python isolated mode and rejects virtual environments configured to inherit system site packages.

`doctor` prints interpreter paths, Python versions, package versions/import failures and CUDA availability. Its default exit status reflects core readiness; `--training` also requires the GPU training stack. `--full-precision` omits bitsandbytes from the training check. Commands preflight required dependencies before executing; registry-only operations and model ID discovery can run without schema libraries. No dependencies are automatically installed. The web Model Lab page displays core import checks and training package discovery without loading CUDA on every refresh. Run its **Check Python dependencies and CUDA (doctor)** action for full diagnostics. This does not prove live vLLM compatibility or successful training.

Press `M` in the TUI to access the numbered menu, or start the web interface:

```sh
PIPKIN_MODEL_LAB_WEB=1 LISTEN_URL=http://127.0.0.1:8787 ./pipkin --web
```

The web dashboard has guided forms and an advanced JSON argument array form, runs one subprocess at a time per server, and provides cancellation and a refreshable log tail. Full logs remain under the Pipkin output directory in `model-lab-logs`. Live job status is in memory and does not survive a server restart. Do not expose this unauthenticated administrative UI through a public tunnel or network binding. Web execution is disabled by default and in container mode. The TUI runs commands synchronously. CLI supports advanced options via `COMMAND --help` (except native `export-reviewed`, whose syntax is below). Registry defaults to `~/pipkin/model-lab`, overridden by `PIPKIN_MODEL_LAB_HOME`.

## 1. Contract

```sh
SCHEMA=examples/model-lab/schema.json
./pipkin model-lab contract --name tickets-v1 --schema "$SCHEMA"
```

Use Draft 2020-12 JSON Schema and JSONL records with `prompt`, optional `system`, and an actual JSON `output` value. Remote references and duplicate system/prompt pairs are rejected. The bundled six examples are plumbing demonstrations, not a production dataset. Raw text uses a string schema with `"x-pipkin-format":"text"`, e.g.:

```json
{"type":"string","x-pipkin-format":"text","enum":["PASS","FAIL","REVIEW"]}
```

For regex, use `pattern` (full match; use syntax compatible with Python and the vLLM backend). For grammars, supply both `x-pipkin-grammar` (Lark for local validation) and `x-pipkin-vllm-grammar` (vLLM EBNF). See `examples/model-lab/text-grammar.schema.json`. Ensure both grammars accept the same language; equivalence is not proven automatically. Use `--mode structured` for constrained raw text. The dataset still uses JSONL, but generated output is unquoted raw text.

## 2. Generate, review and register examples

Teachers use explicitly selected OpenAI-compatible Chat Completions endpoints. For a hosted service, add `--api-key-env OPENAI_API_KEY` or another environment variable name; never put credentials in arguments. Review source data before explicitly authorizing transmission. These commands assume the repository root and the variable `SCHEMA` above.

```sh
./pipkin model-lab generate --schema "$SCHEMA" \
  --prompts examples/model-lab/prompts.jsonl --output candidates.jsonl \
  --model YOUR_TEACHER_MODEL --base-url http://127.0.0.1:8000/v1 --confirm-send

./pipkin model-lab synthesize --schema "$SCHEMA" \
  --task-file examples/model-lab/task.txt --output synthetic.jsonl \
  --model YOUR_TEACHER_MODEL --base-url http://127.0.0.1:8000/v1 \
  --count 150 --batch-size 5 --confirm-send
```

Candidates pass structural validation, not semantic verification. Partial generation retains valid rows and returns nonzero. Inspect/correct candidate JSONL before making its review checklist.

```sh
./pipkin model-lab review-plan --schema "$SCHEMA" --data synthetic.jsonl --output decisions.json
# Edit decisions.json: replace each pending with approve or reject.
./pipkin model-lab review --schema "$SCHEMA" --data synthetic.jsonl \
  --decisions decisions.json --output approved.jsonl
./pipkin model-lab dataset --name tickets-v1 --schema "$SCHEMA" --data approved.jsonl --reviewed
./pipkin model-lab dataset-export --name tickets-v1 --output dataset-v1
```

Decisions bind to the exact dataset SHA-256 and one-based nonblank record index. The `--reviewed` flag is a human attestation, not proof of correctness. Merge separately reviewed sources with `merge --schema "$SCHEMA" --data a.jsonl --data b.jsonl --output merged.jsonl`; conflicting duplicate labels fail and identical examples deduplicate. Registry names are user-versioned and not overwritten.

### Learn from approved Pipkin deliveries

Approve and copy/apply every change in a completed review, then deliberately export that delivery:

```sh
./pipkin model-lab export-reviewed --job /absolute/path/to/job-directory \
  --output edit-example.jsonl --confirm-export
./pipkin model-lab validate --schema examples/model-lab/pipkin-edits.schema.json --data edit-example.jsonl
```

The exporter verifies archive hashes and rejects unreviewed/rejected/unapplied changes, protected paths and nontext data. It reconstructs the prompt from archived inputs, not the current workspace. This is not necessarily the exact original request (project instructions and omitted context may differ). Inspect exported plaintext for secrets, proprietary code and licensing restrictions. There is no silent harvesting. Do not mix incompatible contracts in a dataset.

## 3. Train

Stop vLLM if sharing one GPU. Use original model weights, not an AWQ checkpoint. Start with 0.6B–1.7B parameters on an 8 GB GPU; rank 8, batch 1, length 1024 and accumulation 8 are conservative defaults, not a VRAM guarantee. QLoRA loads NF4 weights and updates adapters only, with completion-only loss. Overlength examples fail rather than intentionally truncating expected JSON.

```sh
RUN="$HOME/pipkin/model-lab/runs/tickets-v1"
./pipkin model-lab train --model Qwen/Qwen3-0.6B \
  --schema dataset-v1/schema.json --data dataset-v1/examples.jsonl \
  --output "$RUN" --epochs 3 --rank 8 --max-length 1024
```

For single-node distributed data parallel training, add `--gpus N` (default 1). Each worker retains a full copy of the base model and adapter. See [Distributed GPU training](distributed-training.md) for native, Docker and Kubernetes examples, diagnostics and limitations.

Supply `--holdout-data independent.jsonl` for an independently authored frozen test set; otherwise `--holdout 0.2 --seed 42` makes a deterministic split. Exact prompt overlap is rejected; semantic/near-duplicate leakage still requires review. The holdout is never passed to the trainer. Outputs include schema, manifest, train/holdout data, adapter, tokenizer and checkpoints. Use `--revision` to pin an immutable base checkpoint; the resolved commit is recorded when available. Failed runs cannot register; use a new output directory for retries. Forced termination can leave a manifest marked `training`. Checkpoint resume is not implemented. `--full-precision` disables 4-bit quantization but still trains LoRA in BF16/FP16. An advisory lock prevents concurrent Model Lab training in the same registry; it does not coordinate other GPU workloads.

## 4. Register and serve

```sh
./pipkin model-lab register --name tickets-v1 --run "$RUN"
./pipkin model-lab list
./pipkin model-lab serve-command --name tickets-v1 --max-model-len 2048
```

Inspect and run the printed shell-quoted command in your vLLM environment. It uses the original base with `--enable-lora`, `--lora-modules`, and the recorded rank. The registry hashes the manifest and adapter contents and references the original run directory instead of copying weights. Keep that directory intact. Check both model IDs using `curl http://127.0.0.1:8000/v1/models`. Keep chat templates and reasoning configuration consistent during training and serving. LoRA support varies by model architecture and vLLM version.

## 5. Benchmark and promote

```sh
./pipkin model-lab benchmark-promote --name tickets-v1 \
  --output "$RUN/benchmark-v1" --mode off \
  --min-examples 30 --min-schema 1 --min-exact 0.9
```

Evaluates the base and adapter against the identical frozen holdout, writes separate reports, and atomically promotes only if quality meets the absolute gates and is no worse than baseline on schema compliance or exact match. Transport errors, incompatible report metadata, changed artifacts and insufficient holdout size block promotion. Failure leaves the previous active pointer intact. Run unconstrained first so decoding does not mask learning, then compare constrained behavior with `--mode structured` or `--mode json_schema`. Exact match is not a sufficient semantic evaluator for open-ended code/research; independently run task tests or rubrics before deploying. Defaults suit deterministic tasks.

Individual commands:

```sh
./pipkin model-lab evaluate --model Qwen/Qwen3-0.6B --schema "$RUN/schema.json" \
  --data "$RUN/holdout.jsonl" --mode off --report baseline.json
./pipkin model-lab evaluate --model tickets-v1 --schema "$RUN/schema.json" \
  --data "$RUN/holdout.jsonl" --mode off --report candidate.json
./pipkin model-lab promote --name tickets-v1 --baseline baseline.json --candidate candidate.json
```

Evaluation writes a report even when a response violates the contract (nonzero exit). Reports include JSON/contract validity, exact match, errors, mean latency, dataset/contract hashes and endpoint metadata. Raw text has no JSON-validity metric. Non-loopback evaluation requires `--confirm-send`. Reports are trusted local evidence, not signed attestations of remote weights. Promotion updates the registry pointer, not the vLLM server. Roll back by re-promoting an older adapter using its passing saved reports and ensure that adapter is served.

## 6. Use a model

```sh
printf '%s\n' 'Checkout is unavailable for everyone.' > prompt.txt
./pipkin model-lab infer --schema "$RUN/schema.json" --model active \
  --prompt-file prompt.txt --mode structured --confirm-send
```

Active model selection uses the contract hash; inference validates the complete output before printing and rejects incomplete responses. Explicit model IDs also work. For native Pipkin file edits, select the served adapter ID in a vLLM provider profile, or opt in to automatic routing with `PIPKIN_MODEL_LAB_USE_ACTIVE_EDITS=1` after promoting against `examples/model-lab/pipkin-edits.schema.json`. Missing/invalid selection fails closed. The serving endpoint must already have the adapter loaded. Ordinary free prompts and hosted models remain unaffected. Native path validation and review/approval still apply.

`PIPKIN_VLLM_SCHEMA_MODE=json_schema` (default) uses OpenAI-compatible `response_format`; `structured` uses modern `structured_outputs.json`; `guided_json` is legacy; `off` disables constraints. Server errors are not silently downgraded. Arbitrary grammar/text contracts use Model Lab `infer` rather than replacing native file-edit JSON. See [vLLM structured outputs](https://docs.vllm.ai/en/latest/features/structured_outputs/) and [TRL SFT](https://huggingface.co/docs/trl/v0.23.0/en/sft_trainer).

## Observability and release checks

Install `langfuse>=3,<4` in the Model Lab Python environment and set `PIPKIN_MODEL_LAB_LANGFUSE=1`, `LANGFUSE_BASE_URL`, `LANGFUSE_PUBLIC_KEY` and `LANGFUSE_SECRET_KEY` to your instance. Training completion and evaluation emit aggregate spans, without raw prompts or replies. Export failure is nonfatal; verify destination before enabling. This is aggregate tracing, not full Langfuse dataset/experiment management.

Run `make test`, `make test-model-lab`, and `make test-e2e`. Real CUDA training, live vLLM deployment, and Langfuse integration must be checked on the target machine before production use. Model Lab runs with local user privileges; use a dedicated account/workspace when handling untrusted data. No multi-user authentication, distributed GPU scheduler, automatic vLLM reload, or checkpoint resume is provided.
