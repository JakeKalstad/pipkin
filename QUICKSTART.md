# Pipkin quickstart

**Private inference / ZDR:** see [Data retention and private inference](docs/data-retention.md) for the standalone Linux quickstart, launch policy, Tunnelbun environment contract, and verification drill.


**Web Console:** Open `/overview` for workspace operations, `/models` for model discovery, `/settings` for provider profiles and cumulative budgets, and `/experiments` for guided A/B testing. See the [Web Console guide](docs/web-console.md).

Choose one inference provider, then add optional LangGraph, Langfuse or Model Lab components as needed. All examples run from a source checkout on a Unix host. Hosted providers require an account, a valid API key and model access; local vLLM and fine-tuning require compatible hardware/software. The offline smoke test needs neither credentials nor a GPU.

## Model catalogues, workflow budgets and A/B testing

Use `pipkin models refresh`, `pipkin models list --provider anthropic` and `pipkin models discover --provider anthropic` to browse public metadata and account-accessible models. Create named profiles in the Models web page or via `pipkin models add-profile`; open the TUI model picker (`m`, then `c`) for the cached catalogue. Configure cumulative budgets and stage routing, then run `pipkin benchmark --spec examples/benchmarks/experiment.json` for a dry run. See [Models, budgets and experiments](docs/experiments.md) for working commands, pricing safety, benchmark reports and dependency audit instructions.

## Fast path: connect Strata for hybrid-memory inference

Install the Niko1221/Strata Terminal using the [Strata guide](docs/strata.md), then install Pipkin with `make install-local`:

```sh
pipkin strata doctor
pipkin strata plan --family qwen --model q2_0 --context 8192
pipkin strata start --family qwen --model q2_0 --context 8192 --confirm-download
pipkin --provider-profile strata-local --web .
```

Choose the model and context to suit your hardware and review the upstream plan before confirming downloads. Stop the named launch with `pipkin strata stop --confirm`. If you already have a running compatible server, use `pipkin models connect-strata --name strata-local` instead.

For guided web setup instead:

```sh
PIPKIN_MODEL_LAB_WEB=1 PIPKIN_STRATA_WEB=1 pipkin --web .
```

Open **Model Lab → Strata** to preview a suggested model, approve its launch,
view live hardware and compare local runtime performance. See the
[Strata guide](docs/strata.md) for details.

## Fast path: connect a hosted provider

```sh
make build
mkdir -p ~/.config/pipkin
cp -n .env.example ~/.config/pipkin/.env
chmod 600 ~/.config/pipkin/.env
```

Edit that file (existing files are not overwritten). For Anthropic, use:

```dotenv
PIPKIN_PROVIDER=anthropic
ANTHROPIC_API_KEY=your-real-key
```

For OpenAI use `PIPKIN_PROVIDER=openai` and `OPENAI_API_KEY`. Both keys may coexist. Remove stale `PIPKIN_MODEL`, `PIPKIN_BASE_URL`, `PIPKIN_API_KEY_ENV` and `PIPKIN_PROVIDER_PROFILE` settings from the file and shell. Explicit named profiles take priority. Then run:

```sh
printf '%s\n' '{"user":"Reply with OK."}' | ./pipkin --snippet
./pipkin .
```

Optional: set `PIPKIN_MODEL` to override the provider model, and `PIPKIN_MAX_OUTPUT_TOKENS=4096` to cap output per request. Project `.env` loading is disabled unless you explicitly set `PIPKIN_TRUST_PROJECT_ENV=1` for a trusted launch directory or select a trusted file using `PIPKIN_ENV_FILE`. A hosted smoke request may incur API charges. The remaining guide is an optional isolated setup for testing all features.

## 1. Build and verify offline

Requires Go 1.23+, Python 3 with `venv`, and `make`. Node/npm are only necessary for the editor extension and its tests.

```sh
make build
python3 -m venv .venv-quickstart
.venv-quickstart/bin/python -m pip install 'jsonschema>=4.23,<5' 'lark>=1.2,<2'
make quickstart-smoke QUICKSTART_PYTHON="$PWD/.venv-quickstart/bin/python"
```

Expected: five `PASS` lines covering a mock vLLM-compatible snippet, model discovery, dataset/contract registration and export, schema-constrained evaluation and inference. The mock returns known fixture outputs. This checks plumbing, not model intelligence or GPU support. It creates isolated temporary configuration and output directories, and never contacts a hosted service.

## 2. Choose a provider

Use a separate quickstart configuration to avoid overwriting your existing Pipkin profiles. Run the following in a fresh shell from the repository root:

```sh
export PIPKIN_BIN="$PWD/pipkin"
export PIPKIN_QUICKSTART_DIR="$(mktemp -d)"
export PIPKIN_CONFIG="$PIPKIN_QUICKSTART_DIR/config.json"
export PIPKIN_ENV_FILE=/dev/null
export PIPKIN_OUTPUT_DIR="$PIPKIN_QUICKSTART_DIR/outputs"
export PIPKIN_MODEL_LAB_HOME="$PIPKIN_QUICKSTART_DIR/model-lab"
cp deploy/config.quickstart.example.json "$PIPKIN_CONFIG"
unset PIPKIN_PROVIDER_PROFILE PIPKIN_AGENT_PROFILE
"$PIPKIN_BIN" --provider-profiles
mkdir -p "$PIPKIN_QUICKSTART_DIR/workspace"
printf 'Hello, Pipkin!\n' > "$PIPKIN_QUICKSTART_DIR/workspace/hello.txt"
printf 'Item,Quantity\nCoffee,2\nTea,3\n' > "$PIPKIN_QUICKSTART_DIR/workspace/inventory.csv"
```

Keep that shell open for the rest of the guide. The isolated config defaults to `local`. Its directory is temporary but is not automatically removed. Do not delete it while you still need its outputs or registry entries. Edit the named profile's `model` or `base_url` if needed. The model IDs below are examples from the supplied profiles, not a guarantee of current account access. No credential is written by the setup.

### OpenAI

```sh
read -rsp 'OpenAI API key: ' OPENAI_API_KEY; echo
export OPENAI_API_KEY
export PIPKIN_PROVIDER_PROFILE=openai
printf '%s\n' '{"user":"Reply with OK."}' | "$PIPKIN_BIN" --snippet
```

Default `gpt-4.1-mini` uses text requests for standard edits. Select `openai-archive` for explicit ZIP deliveries with a Code Interpreter-capable model. Agentic requests at the official OpenAI API can also use hosted archives. Snippets always use text.

### Anthropic Claude

```sh
read -rsp 'Anthropic API key: ' ANTHROPIC_API_KEY; echo
export ANTHROPIC_API_KEY
export PIPKIN_PROVIDER_PROFILE=anthropic
printf '%s\n' '{"user":"Reply with OK."}' | "$PIPKIN_BIN" --snippet
```

Default example: `claude-sonnet-4-6`, native Messages API, 4096 output tokens. If your account does not recognise the ID, change it in the quickstart config.

### xAI Grok

```sh
read -rsp 'xAI API key: ' XAI_API_KEY; echo
export XAI_API_KEY
export PIPKIN_PROVIDER_PROFILE=xai
printf '%s\n' '{"user":"Reply with OK."}' | "$PIPKIN_BIN" --snippet
```

Default example: `grok-4.3`, Chat Completions. Check account access and replace the model ID if needed.

### Local vLLM

In a separate terminal on a supported CUDA Linux machine, use an isolated Python 3.12 environment. Install [uv](https://docs.astral.sh/uv/getting-started/installation/) first if necessary. Do not reuse a system-site-packages environment or the training environment.

```sh
unset PYTHONPATH PYTHONHOME
uv python install 3.12
uv venv --python 3.12 --seed .venv-vllm
uv pip install --python .venv-vllm/bin/python vllm --torch-backend=auto
uv pip check --python .venv-vllm/bin/python
.venv-vllm/bin/python -c 'import sys, torch, huggingface_hub, vllm; print(sys.executable, huggingface_hub.__file__, torch.version.cuda); assert torch.cuda.is_available()'
```

If an existing environment is contaminated, rename it before creating a new one. Check `include-system-site-packages = false` in `.venv-vllm/pyvenv.cfg`. The Hugging Face import should resolve inside the venv, not `/usr/lib/python3/dist-packages`.

```sh
export VLLM_USE_FLASHINFER_SAMPLER=0
.venv-vllm/bin/vllm serve Qwen/Qwen2.5-0.5B-Instruct \
  --host 127.0.0.1 --port 8000 --dtype half \
  --max-model-len 2048 --max-num-seqs 1 \
  --gpu-memory-utilization 0.80 --enforce-eager \
  --attention-backend FLASH_ATTN --enable-lora --max-lora-rank 16
```

These conservative Ampere-compatible defaults avoid the FlashInfer sampling compilation path that can fail with an older `nvcc` (`Unknown option --compress-mode=size`). FlashAttention availability depends on the installed vLLM build and GPU; if it is unavailable, consult the [supported attention backends](https://docs.vllm.ai/en/stable/design/attention_backends/) and select a compatible backend. The workaround is not a universal fix for CUDA toolchain mismatches. See the [vLLM installation guide](https://docs.vllm.ai/en/latest/getting_started/installation/gpu/). An existing endpoint is fine; match its exact model ID and URL. This small model is for verification, not code quality.

Back in the Pipkin shell:

```sh
export PIPKIN_PROVIDER_PROFILE=local
curl -fsS http://127.0.0.1:8000/v1/models
printf '%s\n' '{"user":"Reply with OK."}' | "$PIPKIN_BIN" --snippet
```

If the server requires a key, add `"api_key_env":"VLLM_API_KEY"` to the local profile and export the corresponding secret. Default vLLM edit requests use `response_format` JSON Schema. Set `PIPKIN_VLLM_SCHEMA_MODE=structured` for servers using `structured_outputs.json`, `guided_json` for legacy servers, or `off` to diagnose a constraint compatibility problem. Turning constraints off removes inference-time schema enforcement.

## 3. Open the workspace

After the selected snippet works, open the TUI or web UI. Both use the same isolated config and output directory.

```sh
"$PIPKIN_BIN" "$PIPKIN_QUICKSTART_DIR/workspace"
```

Or start the web server:

```sh
LISTEN_URL=http://127.0.0.1:8787 PIPKIN_MODEL_LAB_WEB=1 \
  "$PIPKIN_BIN" --web "$PIPKIN_QUICKSTART_DIR/workspace"
```

Open <http://127.0.0.1:8787>. Select only `hello.txt`, ask to replace its greeting with `Hello, otter!`, submit a standard delivery, review the diff, then approve and copy if it is correct. Small local models may not reliably perform even simple edits; use a hosted model or larger local model if needed. In the TUI: `s` selects one, `p` prompts, `r` reviews and `m` switches providers.

Open **Spreadsheets** (or **Open spreadsheet** beside `inventory.csv`) to preview a table. Expand the separate-copy editor, queue a numeric edit to B2, and save as `inventory-reviewed.csv`. The original remains untouched. CSV needs no extra dependency; for XLSX run `make install-xlsx` or set `PIPKIN_XLSX_PYTHON` to a suitable openpyxl environment.

The administrative web UI is local-only and unauthenticated. Do not expose it via a public port or tunnel. Model Lab web execution must be explicitly enabled and is disabled in container mode.

## 4. Add LangGraph (optional)

LangGraph is a local orchestration runner, not a model provider. You can use it with any of the four providers above. Start with one review pass rather than a long graph.

```sh
python3 -m venv .venv-langgraph
.venv-langgraph/bin/python -m pip install -r requirements-langgraph.txt
python3 - "$PIPKIN_CONFIG" "$PWD/.venv-langgraph/bin/python" <<'PY'
import json, sys
from pathlib import Path
p=Path(sys.argv[1]); config=json.loads(p.read_text())
config['langgraph_python']=sys.argv[2]
config['agent_profile']='focused'
p.write_text(json.dumps(config, indent=2)+'\n')
PY
.venv-langgraph/bin/python -c 'from langgraph.graph import StateGraph; print("LangGraph installed")'
"$PIPKIN_BIN" --agent-profiles
```

With the chosen provider still exported, restart the UI, select **Agentic mode** or press `P` in the TUI. Or submit an isolated CLI delivery:

```sh
printf '["hello.txt"]\n' > "$PIPKIN_QUICKSTART_DIR/files.json"
printf 'Replace the greeting with Hello, otter!\n' > "$PIPKIN_QUICKSTART_DIR/task.txt"
"$PIPKIN_BIN" --agent-profile focused --agentic --workflow \
  --files-from "$PIPKIN_QUICKSTART_DIR/files.json" \
  --prompt-file "$PIPKIN_QUICKSTART_DIR/task.txt" \
  "$PIPKIN_QUICKSTART_DIR/workspace"
```

Inspect the saved delivery and its intermediate draft before applying. `focused` requests a draft and one review; `thorough` allows two reviews; project-specific graphs may use additional planning/auditing calls. Select `builtin` to remove the Python runner dependency. Hosted calls cost tokens per stage. The archive workflow returns sparse changes and reuses the original upload; text providers can return exact replacements instead of complete files. Text-only reviews do not execute project tests. For a failed review with a verified candidate, use `pipkin --recover-candidate /absolute/path/to/failed/job --confirm-recovery` to create a manual review without another model call. See [archive efficiency and recovery](docs/archive-efficiency.md).

## 5. Add Langfuse (optional)

Langfuse observes model calls; it is independent of LangGraph. Use an existing Langfuse project for the quickest verification:

```sh
read -rp 'Langfuse base URL (e.g. https://cloud.langfuse.com): ' LANGFUSE_BASE_URL
read -rsp 'Langfuse public key: ' LANGFUSE_PUBLIC_KEY; echo
read -rsp 'Langfuse secret key: ' LANGFUSE_SECRET_KEY; echo
export LANGFUSE_BASE_URL LANGFUSE_PUBLIC_KEY LANGFUSE_SECRET_KEY
export PIPKIN_LANGFUSE_CAPTURE_IO=0
printf '%s\n' '{"user":"Reply with OK."}' | "$PIPKIN_BIN" --snippet
```

Open your Langfuse project and inspect the `pipkin-snippet` trace. For a reviewed delivery, look for `Langfuse accepted the trace export` in the review. Capture of raw inputs/outputs remains off by default; enable it only for data you are allowed to transmit. 
### Self-host Langfuse locally

If you do not already have a Langfuse project, use Docker Compose 2.30+, `curl` and `openssl`. The included script uses the same pinned upstream release as the README and creates private infrastructure credentials once, without overwriting an existing credential file. It runs Langfuse and its dependencies in a dedicated Compose project; your host Pipkin and vLLM processes remain separate.

```sh
./scripts/quickstart-langfuse.sh up
./scripts/quickstart-langfuse.sh ps
# If needed: ./scripts/quickstart-langfuse.sh logs
```

Open <http://localhost:3000>, create a project and API keys, then use the previous section with `LANGFUSE_BASE_URL=http://127.0.0.1:3000`. Keep `.env.langfuse` private and out of version control. `./scripts/quickstart-langfuse.sh down` stops this dedicated stack without deleting its volumes. Do not run it alongside another stack already using the same ports. For the combined Pipkin/vLLM/Langfuse Compose deployment see the [full Compose instructions](README.md#connect-langfuse-or-run-it-locally). Both host and Compose workflows support LangGraph and Langfuse together.

For Model Lab aggregate metrics, also install `langfuse>=3,<4` in the training environment and export `PIPKIN_MODEL_LAB_LANGFUSE=1`. This does not create full Langfuse datasets or experiments.

## 6. Fine-tuning demo (CUDA)

Train a tiny support-ticket classifier for a fictional software company. It routes tickets into `bug`, `feature`, or `question` and flags widespread production incidents as urgent. No hosted teacher, real customer data, or API credentials are required. A first run downloads public model weights and dependencies; subsequent runs can reuse the cache.

The [bundled demo](examples/model-lab/ticket-demo/README.md) contains a schema, 48 labelled synthetic training examples, 12 independent holdout examples and a separate demonstration prompt. This is a learning exercise, not evidence of production quality. The existing six-example smoke fixtures remain available.

### A0. Install lightweight Model Lab (no GPU required)

This is enough for validation, dataset management, constrained inference and evaluation against any compatible model server. Run from the checkout:

```sh
make build
make install-model-lab-core
"$PIPKIN_BIN" model-lab doctor
```

The core environment is installed under `~/.config/pipkin/model-lab-core-venv` and discovered automatically. If you prefer Python 3.12, use `make install-model-lab-core MODEL_LAB_PYTHON="$(uv python find 3.12)"` after `uv python install 3.12`. No activation or export is necessary. Core-only users can skip training and use the bundled schema/prompt with a served base model. If an old `PIPKIN_TRAIN_PYTHON` override is set, unset it or point `PIPKIN_MODEL_LAB_PYTHON` to the core interpreter explicitly. `doctor` may report training unavailable while core readiness is true; that is expected on CPU-only machines.

### A. Set up training

Stop vLLM before training on a shared GPU. Use the original model weights rather than an AWQ checkpoint. Run from the repository root in the isolated Pipkin shell from section 2.

```sh
unset PYTHONPATH PYTHONHOME
uv python install 3.12
uv venv --python 3.12 --seed .venv-model-lab
uv pip install --python .venv-model-lab/bin/python torch --torch-backend=auto
uv pip install --python .venv-model-lab/bin/python -r requirements-model-lab.txt
uv pip check --python .venv-model-lab/bin/python
"$PIPKIN_BIN" model-lab doctor --training
```

If the CUDA check fails, install a compatible PyTorch build using the [official selector](https://pytorch.org/get-started/locally/). Do not mix the vLLM and training dependencies.

### B. Inspect and train

```sh
DEMO="$PWD/examples/model-lab/ticket-demo"
SCHEMA="$DEMO/schema.json"
DATA="$DEMO/train.jsonl"
HOLDOUT="$DEMO/holdout.jsonl"
BASE=Qwen/Qwen2.5-0.5B-Instruct
NAME="ticket-demo-$(date +%s)"
RUN="$PIPKIN_MODEL_LAB_HOME/runs/$NAME"
cat "$SCHEMA"
cat "$DATA"
cat "$HOLDOUT"
"$PIPKIN_BIN" model-lab validate --schema "$SCHEMA" --data "$DATA"
"$PIPKIN_BIN" model-lab validate --schema "$SCHEMA" --data "$HOLDOUT"
"$PIPKIN_BIN" model-lab contract --name "$NAME" --schema "$SCHEMA"
"$PIPKIN_BIN" model-lab dataset --name "$NAME" --schema "$SCHEMA" --data "$DATA" --reviewed
"$PIPKIN_BIN" model-lab train --model "$BASE" --schema "$SCHEMA" --data "$DATA" \
  --holdout-data "$HOLDOUT" --output "$RUN" --epochs 2 --rank 4 --max-length 512 --accumulation 1
"$PIPKIN_BIN" model-lab register --name "$NAME" --run "$RUN"
"$PIPKIN_BIN" model-lab serve-command --name "$NAME" --max-model-len 2048
```

Inspect all training labels before using `--reviewed`. Each row contains a prompt and expected JSON output. The trainer learns from the assistant completion, not the holdout. For the shortest smoke run use one epoch and the original `examples/model-lab/examples.jsonl` plus `quickstart-holdout.jsonl` instead. If NF4 fails, retry with a new name/run and `--full-precision` (unquantized LoRA, more VRAM).

### C. Serve the adapter

In the separate vLLM terminal, run `source .venv-vllm/bin/activate` from the repository root, export `VLLM_USE_FLASHINFER_SAMPLER=0`, then copy the exact printed serve command (it includes the resolved base revision and adapter path). Append the following flags to that command:

```text
--dtype half --max-num-seqs 1 --gpu-memory-utilization 0.80 --enforce-eager --attention-backend FLASH_ATTN
```

Do not use `eval`. Wait until `/health` succeeds, then return to the Pipkin shell:

```sh
curl -fsS http://127.0.0.1:8000/health
"$PIPKIN_BIN" model-lab model-ids --base-url http://127.0.0.1:8000/v1 --confirm-send
```

### D. Use the fine-tuned model

```sh
"$PIPKIN_BIN" model-lab infer --schema "$RUN/schema.json" --model "$NAME" \
  --prompt-file "$DEMO/prompt.txt" --mode structured --confirm-send
cat "$DEMO/expected.json"
```

The expected result is `{"category":"bug","urgent":true}`. Constrained generation enforces structure but cannot guarantee the correct classification. Try editing a copy of `prompt.txt` to ask for a feature or information.

For a standard Pipkin snippet, generate a dedicated provider profile without touching the other profiles:

```sh
python3 - "$PIPKIN_CONFIG" "$NAME" <<'PY'
import json, sys
from pathlib import Path
p = Path(sys.argv[1]); cfg = json.loads(p.read_text())
cfg.setdefault('provider_profiles', {})['ticket-demo'] = {
    'provider': 'vllm', 'base_url': 'http://127.0.0.1:8000/v1', 'model': sys.argv[2]}
p.write_text(json.dumps(cfg, indent=2) + '\n')
PY
python3 - "$SCHEMA" "$DEMO/prompt.txt" <<'PY' | "$PIPKIN_BIN" --provider-profile ticket-demo --snippet
import json, sys
from pathlib import Path
schema = json.loads(Path(sys.argv[1]).read_text())
print(json.dumps({'system': 'Return only JSON matching this schema: ' + json.dumps(schema, ensure_ascii=False, sort_keys=True), 'user': Path(sys.argv[2]).read_text().strip()}))
PY
```

The normal snippet is prompt-only, not guaranteed to satisfy the custom schema. Use Model Lab `infer` for validated structured output. Do not route native Pipkin file edits to this classifier: that uses a different contract.

### E. Measure learning versus constrained decoding

```sh
for mode in off structured; do
  for model in "$BASE" "$NAME"; do
    label=base; [ "$model" != "$BASE" ] && label=adapter
    "$PIPKIN_BIN" model-lab evaluate --schema "$RUN/schema.json" --data "$RUN/holdout.jsonl" \
      --model "$model" --mode "$mode" --max-tokens 128 \
      --report "$RUN/$label-$mode.json" || echo "Evaluation failed or found invalid output: $label-$mode"
  done
done
```

Inspect the four reports. Compare the base and adapter with constraints off to measure learned formatting and classification, then compare with constraints on to measure the combined system. Exact match checks the category and urgency together. Do not promote this demo: twelve holdout items are too few for deployment decisions. Use a larger independent holdout and the gates in the [Model Lab operator guide](docs/model-lab.md).

## 7. Browse Model Lab in the web UI

Start Pipkin from the **repository root** with the isolated environment above (the bundled sample schema/data paths are checkout-relative):

```sh
PIPKIN_MODEL_LAB_WEB=1 LISTEN_URL=http://127.0.0.1:8787 "$PIPKIN_BIN" --web .
```

Visit <http://127.0.0.1:8787/model-lab>. The Dependency health panel shows both interpreter paths and package status. Run its doctor action to check actual training imports and CUDA availability. The registry table lists contracts, reviewed datasets, adapters and active selections. Open an entry to inspect its schema, sample records or manifest. Create a new contract by pasting JSON directly, or register an existing file. Form fields suggest registered schema paths, model IDs and run directories. Use **Discover served model IDs** to query the exact endpoint explicitly; the discovered IDs remain visible during the current web-server session. Register a new immutable name for revisions, export datasets for training, and use the existing evaluation and promotion controls. In the terminal use `M`; for scripting use `pipkin model-lab --help`. Registry metadata does not itself prove that artifacts pass integrity checks or that an adapter is currently served.

## 8. Docker alternative

Docker Compose is for inference and workspace operations; Model Lab training and its administrative web execution remain host-side. Configure the checkout `.env` with `PIPKIN_WORKSPACE`, UID/GID and provider values as described in the [README](README.md#docker-compose-cheat-sheet). From the checkout, for the bundled local inference stack:

```sh
# Isolated Compose runtime settings, leaving any existing checkout .env untouched.
cat > "$PIPKIN_QUICKSTART_DIR/docker.env" <<'ENV'
PIPKIN_PROVIDER=vllm
PIPKIN_BASE_URL=http://vllm:8000/v1
PIPKIN_MODEL=Qwen/Qwen2.5-0.5B-Instruct
ENV
mkdir -p "$PIPKIN_QUICKSTART_DIR/docker-config"
PIPKIN_CONFIG_DIR="$PIPKIN_QUICKSTART_DIR/docker-config" \
PIPKIN_DOCKER_ENV="$PIPKIN_QUICKSTART_DIR/docker.env" \
PIPKIN_WORKSPACE="$PIPKIN_QUICKSTART_DIR/workspace" \
PIPKIN_UID="$(id -u)" PIPKIN_GID="$(id -g)" \
VLLM_MODEL=Qwen/Qwen2.5-0.5B-Instruct VLLM_MAX_MODEL_LEN=2048 \
docker compose --profile vllm up -d --build pipkin vllm
```

Ensure the container runtime configuration selects provider `vllm`, model `Qwen/Qwen2.5-0.5B-Instruct` and `http://vllm:8000/v1` (the host quickstart config uses loopback and is not suitable unchanged inside a container). For hosted inference start only `pipkin` after setting the chosen credentials in the runtime environment. The README covers the published image, host-gateway connection and local Langfuse overlay.

## 9. Troubleshooting and full checks

| Symptom | Check |
| --- | --- |
| Unexpected provider or model | `pipkin --provider-profiles`; named profiles override legacy endpoint/model variables. |
| 401/403 from a hosted API | API key variable, account access, model ID. |
| vLLM connection fails | Server readiness, port and `/v1/models`; Docker loopback is not host loopback. |
| Model Lab cannot import dependencies | `make install-model-lab-core`; run `pipkin model-lab doctor` and check interpreter overrides. |
| Training dependencies or CUDA unavailable | `pipkin model-lab doctor --training`; install the GPU training stack separately. |
| `ResolvedRevision` import error / system Python packages | Recreate isolated venv using uv and Python 3.12; unset `PYTHONPATH` and `PYTHONHOME`. |
| `nvcc` unknown `--compress-mode=size` | Disable FlashInfer sampler, use supported attention backend, and check `nvcc --version`, `CUDA_HOME`, `torch.version.cuda`. |
| CUDA OOM | Stop competing inference, lower sequence length/rank, use smaller base; check compatible PyTorch/bitsandbytes. |
| Schema request rejected | Confirm server constraint support and mode; inspect model's chat template and output limits. |
| Model Lab button disabled | Use `PIPKIN_MODEL_LAB_WEB=1` on a trusted host, not the Compose container. |
| XLSX preview fails | Install the XLSX helper; verify file is visible and a regular file. |
| LangGraph not selected | Check `langgraph_python`, `--agent-profiles`, and explicit agent profile. |
| No Langfuse trace | Check project keys, URL, network, and delivery trace status. |

```sh
make test
make test-e2e
make test-model-lab  # Python needs jsonschema and lark
```

Real provider calls, GPU training, vLLM LoRA serving and Langfuse delivery are target-machine checks; the offline tests do not establish those integrations work on your machine. For full options see [README](README.md) and [Model Lab](docs/model-lab.md).

## Optional: use a Kubernetes GPU instead

Local execution remains the default. No Kubernetes dependency is needed for local use. If you already have a GPU-enabled NVKE, EKS, GKE, AKS, k3s or other Kubernetes workload cluster, set the explicit context and namespace and run `pipkin model-lab kube discover`. The [Kubernetes quickstart](docs/kubernetes.md) covers existing vLLM endpoints, the bundled ticket demo, remote training, fetching artifacts, serving, and cleanup. Open Model Lab → Optional compute in the browser or terminal (`M`) to save a compute profile, check a cluster, submit a job, inspect its persistent record, retrieve artifacts, and deploy or forward vLLM. See the guide for Helm bootstrap, versioned images and optional S3/MinIO storage.

### Optional local Docker training (no cluster)

Stop vLLM, then run `make training-image`. In Model Lab → Optional compute → Local container, use the default bundled ticket demo and a fresh output directory. Register the resulting adapter using Fine-tune and serve. CLI equivalent:

```sh
./pipkin model-lab kube container-train --demo-dir examples/model-lab/ticket-demo --output "$PWD/ticket-docker-v1" --confirm-submit
```

No host training environment is needed. Docker with NVIDIA GPU support is required; the first run downloads model weights.

## Optional: train on multiple GPUs

Leave all settings unchanged on a one-GPU machine. For native training on two GPUs, add `--gpus 2` to the demo training command (standard LoRA is the simplest starting point). `pipkin model-lab doctor --training --full-precision` reports the visible device count and NCCL availability. For local Docker and Kubernetes training, the same `--gpus 2` option requests two GPUs; on Kubernetes both must fit on the same node. Rebuild or publish the training image from this checkout first. The web/TUI training forms expose the GPU count. DDP distributes training examples, not model weights; every GPU must fit the base model and adapter. See the [distributed training tutorial](docs/distributed-training.md) for complete commands and checks.

Optional CPU-only verification (PyTorch installed): `make test-distributed-runtime`. This exercises a real collective, not actual GPU fine-tuning.

### Optional: FSDP and multiple nodes

For two local GPUs, add `--parallelism fsdp --full-precision --gpus 2` to native training. For a Kubernetes cluster, choose `--nodes 2 --gpus 1 --parallelism fsdp --storage-class YOUR_RWX_CLASS` in the remote demo plan; review before adding `--confirm-submit`. Native multi-host execution requires explicit rank and rendezvous settings. These are experimental unquantized LoRA paths; see the [multi-node tutorial](docs/distributed-training.md#multi-node-training-and-fsdp-experimental). Single-GPU defaults are unchanged.
