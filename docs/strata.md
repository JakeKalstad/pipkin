# Strata inference

Pipkin supports Strata as a first-class OpenAI-compatible text provider. Use it
to run models whose weights exceed GPU VRAM, subject to the selected engine's
supported architectures, quantizations, system RAM and disk requirements.

## 1. Install and manage Niko1221/Strata

Pipkin's managed-runtime adapter is specifically for the
[Niko1221/Strata Terminal](https://github.com/Niko1221/Strata) (formerly
stjackin/strata). Other Strata implementations remain usable as manually
started OpenAI-compatible servers, but do not use these lifecycle commands.

### Install once

Build Pipkin, then download and inspect the upstream installer from the
[official release](https://github.com/Niko1221/Strata/releases) and
[installation guide](https://github.com/Niko1221/Strata/blob/main/docs/INSTALL.md).
On Linux, as your ordinary user:

```sh
make install-local
curl -fL --connect-timeout 15 --max-time 120 \
  https://github.com/Niko1221/Strata/releases/latest/download/install.sh \
  -o strata-install.sh
less strata-install.sh
sha256sum strata-install.sh
```

After checking the script and its digest, explicitly run:

```sh
pipkin strata install --script ./strata-install.sh \
  --sha256 '<reviewed-sha256>' --confirm
pipkin strata doctor
```

Pipkin runs only the reviewed script bytes, as your user, not as root. This
pin is for the installer **script**, not a guarantee that the script pins the
engine release it downloads; upstream's first-install trust model is documented
in [Strata security](https://github.com/Niko1221/Strata/security).
You can instead use an existing official Terminal installation. Pipkin finds
`strata` on PATH or in `~/.local/bin`, or accepts an absolute trusted path via
`PIPKIN_STRATA_BIN`. No CUDA system packages or drivers are installed by Pipkin.

### Preview memory and download requirements

```sh
pipkin strata plan --family qwen --model q2_0 --context 8192
```

The model variant above is an example from upstream's
[launch guide](https://github.com/Niko1221/Strata/blob/main/docs/TERMINAL_LAUNCH.md),
not a recommendation or guarantee of fit. Start with a modest context and
one request at a time. The upstream planner determines the available model,
engine, hardware and required downloads; its output is returned unchanged.
It is an estimate, not a successful GPU load or throughput measurement.

### Download, tune, launch and connect

```sh
pipkin strata start --family qwen --model q2_0 --context 8192 \
  --confirm-download
pipkin --provider-profile strata-local --web .
```

The start command runs the upstream plan again, aborts if it fails, and uses
Strata's own download, preparation, tuning and background launch machinery.
It binds to loopback only and verifies the advertised model ID before creating
a new Pipkin profile. The default launch name is `strata-local`; the
upstream saved preset is `pipkin-strata-local`.

Flags: `--name` selects another launch/profile name, `--port` selects a local
port, `--data-dir` controls new download storage, `--gpu` selects device
indices and `--parallel` controls concurrency. `--vision` defaults to off
for text workloads. For an existing model, choose `--model-path /absolute/path`
instead of `--model`; or use `--preset NAME` to start an existing Strata
preset with Pipkin's explicit launch settings. Pipkin never requests a model
move or restart.

For a key-protected loopback server, export a suitable API key in your trusted
environment and add `--key-env STRATA_API_KEY` to plan/start. Only the variable
name is saved in Pipkin's profile. If there are multiple advertised API IDs,
use `--api-model EXACT_ID`. A compatible existing profile is verified and
reused without overwriting its limits; use a new name for a different route.
Use `--no-connect` to manage the server without saving a profile.

### Inspect and stop

```sh
pipkin strata status
pipkin strata models
pipkin strata downloads
pipkin strata monitor
pipkin strata scan --path /absolute/model/directory
pipkin strata stop --confirm
```

The monitor returns one live JSON snapshot from the local API. Add
`--port` and `--key-env STRATA_TELEMETRY_KEY` if appropriate. Scan can also
verify model hashes with `--verify-sha` (slow for large weights).
A stop is scoped by the same `--name` passed to start and requires explicit
confirmation because requests in progress may be interrupted.

Available launch switches and engine/model support are upstream-specific.
Model Lab's Overview and Setup pages include read-only Strata doctor,
installed-model, download-progress and telemetry actions. They require the
existing Model Lab web execution opt-in. The dedicated Strata console also
supports approved installation, planning, starting and named stopping.

### Guided web console

Run Pipkin on the trusted local host as your ordinary user:

```sh
PIPKIN_MODEL_LAB_WEB=1 PIPKIN_STRATA_WEB=1 pipkin --web .
```

Open **Model Lab → Strata** (or `/strata`). The first opt-in enables read-only
probes, plans and synthetic benchmarking. The second enables specifically
confirmed installs and runtime mutations. Both are unavailable in container
or ZDR mode. To enable the installer button, additionally set
`PIPKIN_STRATA_INSTALLER` to the absolute path of the reviewed script and
`PIPKIN_STRATA_INSTALLER_SHA256` to its reviewed digest before starting Pipkin.

1. Inspect the installation and hardware, then review suggested model variants.
2. Choose a model, context, port and launch name (or supply an existing model path).
3. Preview the upstream launch plan; review its full output. The approval
   expires after ten minutes and is consumed on launch.
4. Confirm download and start. When the local API responds, Pipkin verifies the
   advertised model and saves the named provider profile.
5. Use the named status and stop controls to manage that launch.

The launcher runs asynchronously; refresh the operation log to see progress.
Cancelling its local command may leave upstream background work, so inspect
download and launch status afterwards. Do not run training or another GPU
workload concurrently when planning a launch or measuring performance.

### Hardware dashboard and recommendations

The Live hardware tab refreshes every five seconds. It reads Linux system RAM,
home-filesystem free space, CPU thread count and NVIDIA driver-reported VRAM,
utilization and temperature. A saved local Strata profile supplies versioned
serving telemetry (model, context, request counts, answer and prefill rates).
Stale or missing telemetry is explicitly unavailable.

```sh
pipkin strata recommend
```

The CLI prints observed hardware and a conservative screening of model tiers
based on the [upstream model guide](https://github.com/Niko1221/Strata/blob/main/docs/MODELS.md).
This is a shortlist, not a fit guarantee: the thresholds use one GPU's
available memory, system memory headroom and projected home-disk space.
AMD, Intel, Apple, disk-streaming and multi-GPU placement still need upstream
planning; unavailable readings cannot qualify a recommendation. The smallest
eligible candidate is selected by default for preview, not downloaded.

### Compare Strata and vLLM

Create or connect named local profiles (literal loopback IP URLs ending in
`/v1`) for both runtimes. Open the benchmark panel or run:

```sh
pipkin strata benchmark --strata-profile strata-local --vllm-profile vllm-local --runs 3 --max-tokens 256 --confirm
```

The suite warms each selected arm once and alternates the request order,
using the same bundled prompts, temperature and output cap. No workspace
files are sent. It measures end-to-end latency and server-reported completion
tokens per second of total request duration, not TTFT or decode speed.
The exact-answer task is a limited sanity check, not code-quality evaluation.
Missing token usage is not guessed. Reports are stored under
`PIPKIN_OUTPUT_DIR/strata-benchmarks` (default
`~/pipkin/outputs/strata-benchmarks`); the web console displays the most recent
run since starting Pipkin.

For an 8 GiB GPU, stop the first engine before measuring the other. Run the
same command with only `--strata-profile` or only `--vllm-profile` each time
and compare the two JSON reports using matching repetition and output settings.
Pipkin does not automatically stop or start vLLM. Model size, quantization,
context, caches and background loads all affect the comparison.

## 2. Connect an already-running Strata server

From the Pipkin checkout, build and install the current binary:

```sh
make install-local
pipkin models connect-strata --name strata-local
```

This queries the running server and saves a named provider profile. It selects
the advertised model only if there is exactly one; otherwise supply its exact
ID using `--model`. It never replaces existing profiles or changes the
default provider. Select the new profile explicitly:

```sh
pipkin --provider-profile strata-local --web .
# Or open the terminal picker:
pipkin --provider-profile strata-local .
```

For another host/port or authenticated server:

```sh
pipkin models connect-strata --name strata-remote \
  --base-url https://inference.example.net/v1 \
  --key-env STRATA_API_KEY --model exact-advertised-id
```

Set the named environment variable in Pipkin's process environment first. Use
loopback for unauthenticated endpoints; use authenticated HTTPS or a trusted
private network for remote inference. Never put the secret itself in the profile.

The default connection command uses 16,000 context bytes and 2,048 output tokens
to keep initial tests small. Adjust these independently after testing the
model's actual context capacity, leaving room for model output:

```sh
pipkin models connect-strata --name strata-larger --model exact-advertised-id \
  --context-bytes 64000 --output-tokens 4096
```

Context bytes are not model tokens. The optimal values depend on the model and
hardware.

### Web, TUI or manual configuration

In **Settings → Runtime profiles**, select `strata`, enter the exact model ID,
and leave the base URL blank to use the local default. In **Models**, discover
models using that profile. The TUI model picker (`m`) also lists named profiles.

Alternatively, merge a profile into the existing `provider_profiles` section
of `~/.config/pipkin/config.json`:

```json
{
  "provider_profiles": {
    "strata-local": {
      "provider": "strata",
      "base_url": "http://127.0.0.1:8080/v1",
      "model": "exact-advertised-id",
      "max_context_bytes": 16000,
      "max_output_tokens": 2048
    }
  }
}
```

For a temporary direct provider selection:

```sh
export PIPKIN_PROVIDER=strata
export PIPKIN_BASE_URL=http://127.0.0.1:8080/v1
export PIPKIN_MODEL=exact-advertised-id
export PIPKIN_MAX_CONTEXT_BYTES=16000
export PIPKIN_MAX_OUTPUT_TOKENS=2048
pipkin models discover
pipkin --web .
```

Remove stale `PIPKIN_PROVIDER_PROFILE` and `PIPKIN_API_KEY_ENV` overrides when
switching from a hosted provider. For unauthenticated loopback discovery alone,
`pipkin models discover --provider strata` uses the default URL.

## 3. Use Strata

Start with Free Prompt, then try a standard edit of one small file. Review the
result before approving it. Agentic draft/review workflows, stage-specific
routing, token usage (when the server reports it), Langfuse and the usual
file-context budgets use Pipkin's existing transport.

Strata sends text through `/v1/chat/completions`; it does not send vLLM-specific
guided-decoding fields. Pipkin validates model-generated edit JSON and allows
one format retry, as for other compatible text providers. Generation timeouts
are bounded at 30 minutes per request and 60 minutes per workflow involving
Strata; shorter parent deadlines and cancellation still apply.

## Scope and next steps

Pipkin delegates Niko1221/Strata installation, model downloads, hardware tuning,
launch supervision and telemetry to the upstream Terminal. It does not invent
a VRAM/RAM/NVMe placement estimator or independently qualify actual model fit,
nor does it manage drivers or server-side API tool configuration. Launching
another model on the same GPU requires checking the upstream plan and
explicitly stopping other workloads where necessary.

Training and adapter promotion remain vLLM-specific.
Other OpenAI-compatible Strata endpoints can still be connected manually.
The separate ZDR confinement policy remains vLLM-only. Configured Langfuse
may receive traces according to existing settings. Actual model load, GPU
performance, upstream installer execution and platform-specific runtime
compatibility must be tested on the target host.
