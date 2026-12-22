# Data retention and private inference

Pipkin has two process-wide retention policies. The mode is fixed **before**
Pipkin loads configuration or handles a request. It cannot be changed in the
web UI or through MCP.

| Policy | Standard (default) | ZDR |
| --- | --- | --- |
| Conversations, prompts, input/result ZIPs, reviews, token metadata | Existing output directory and history | Private, temporary RAM-backed session |
| Workspace changes, exports | Existing approval workflow | Read-only workspace; no apply/export |
| Inference | Configured provider | One explicitly approved private vLLM endpoint |
| Langfuse / hosted tools | Optional | Disabled |
| Existing config and history | Used normally | Not imported; original files untouched |
| Session expiry | Not imposed | Process exit or maximum session age (default 8 hours) |

ZDR refers to Pipkin's **local request-content retention policy**, not an
independently certified guarantee for all systems that receive its output.
Pipkin still temporarily processes the selected source, prompts, completions
and job data so that interactive review works. It removes the private session
on normal exit, expiry and catchable termination. No retention migration is
needed; standard mode is unchanged. This does not erase data previously saved
in standard mode.

## Quick start (Linux)

On a modern Linux host (amd64 or arm64), with Landlock ABI 3 or newer enabled
(kernel 6.2+), a writable tmpfs, and no swap or a cgroup-v2 memory swap limit
of zero:

```sh
export PIPKIN_RETENTION=zdr
export PIPKIN_ZDR_BASE_URL=http://127.0.0.1:8000/v1
export PIPKIN_MODEL=my-served-model
export LISTEN_URL=http://127.0.0.1:8787

pipkin --retention-status
pipkin --web /absolute/path/to/workspace
```

The vLLM provider and base URL default to the approved endpoint in ZDR mode.
If supplied, `PIPKIN_PROVIDER` must be `vllm` and `PIPKIN_BASE_URL` must
match the approved URL. An optional `PIPKIN_API_KEY_ENV` names an environment
variable holding a dedicated local inference credential. Do not use a hosted
provider key. No old dotenv or Pipkin config file is read in ZDR mode; supply
launch configuration through the environment. Use an exact model ID as served
by vLLM. No fallback model or inference endpoint is selected.

The endpoint must use a literal loopback, RFC1918 or IPv6 ULA address, ending
in `/v1`. DNS names, arbitrary public IPs, proxies, redirects, file-upload
APIs and hosted tools are not permitted. Use HTTPS when crossing an untrusted
network; HTTP over a managed encrypted WireGuard overlay or loopback is a
deployment decision. The web UI stays on loopback (use an authenticated
Tunnelbun service tunnel if remote access is needed).

### Environment contract for Tunnelbun

| Variable | Value |
| --- | --- |
| `PIPKIN_RETENTION` | `zdr` (explicitly set by workload policy) |
| `PIPKIN_ZDR_BASE_URL` | One approved vLLM URL, e.g. `http://10.203.2.5:8000/v1` |
| `PIPKIN_MODEL` | Exact served model name |
| `PIPKIN_PROVIDER` | Optional; `vllm` |
| `PIPKIN_BASE_URL` | Optional; must equal the approved URL |
| `PIPKIN_ZDR_TMPFS` | Workload-private writable tmpfs mount, default `/dev/shm` |
| `PIPKIN_ZDR_SESSION_TTL` | Go duration from `1m` to `24h`, default `8h` |
| `PIPKIN_API_KEY_ENV` | Optional name of dedicated service API key variable |
| `LISTEN_URL` | Loopback web listener if using web mode |

Pipkin checks that its scratch is an actual tmpfs, creates a private 0700
session directory, and replaces HOME, XDG, temp, config and output locations.
Landlock confines file opens for writing, creation, removal, rename and
truncation to that session. Core dump limits and process dumpability are
disabled. Missing kernel support, unusable scratch, active swap without
a zero-swap cgroup or an invalid inference configuration causes launch to
fail instead of falling back to persistent storage. If a container or
systemd sandbox blocks the Landlock syscalls, permit those three syscalls
within the otherwise confined service; do not disable the sandbox.

For Tunnelbun use a dedicated unprivileged service account and private tmpfs
per workload, a read-only source bind where appropriate, cgroup
`MemorySwapMax=0`, a memory limit sized for ZIPs and diffs, `LimitCORE=0`,
no payload logging, no shared output mount, and an outbound firewall allowing
only the selected inference service. Tear down the whole workload cgroup and
tmpfs on termination. Do not inject user-provided environment overrides for
the retention policy, scratch, provider, endpoint or internal bootstrap
variables. These are trusted deployment settings, not an adversarial sandbox
for arbitrary executable code or a malicious host administrator.

`pipkin --retention-status` is a launch-time preflight: exit 0 means the local
policy initialized and inference configuration is valid. The JSON status and
web `GET /retention` expose local controls, with
`remote_retention_verified=false` by design. The wizard should distinguish
local controls ready from inference-side retention verified.

### Supported workflows

- Web: free prompts with selected file context, multi-turn conversations,
  deliveries, built-in agentic review, review decisions and diffs. Imported projects in the private session workspace can be modified or removed after explicit approval. Explicit browser ZIP downloads are allowed; they leave the session and may persist on the client.
- TUI: live prompts, delivery creation, and review in the running session.
- MCP: prompt, conversations, submit, jobs and review; unsupported tools are
  neither advertised nor callable.
- CLI: `--snippet` for a single in-memory inference result via stdin/stdout,
  and `--retention-status` for launch checks.

One-shot CLI commands that would emit a durable ZIP or expect a saved job in
a later process (`--workflow`, `--llm`, `--zip`, `--review`, `--apply`,
`--output`) are intentionally rejected. The editor extension's conventional
cross-process review/export workflow is not ZDR enabled. Model Lab, catalogue,
experiments, external editors, spreadsheet writes, MkDocs, persistent setup
and changes outside the private imported workspace are unavailable. Agentic workflows execute the native Go
stage runner rather than a Python subprocess.

## Inference side is a separate responsibility

vLLM must itself be operator-managed, not an arbitrary proxy targeting a
hosted API. On the selected version check `vllm serve --help` and disable
request/prompt/output logging, prompt prefix caching and optional tracing
or persistent KV-cache connectors. For example, recent vLLM versions offer
`--disable-log-requests` and `--no-enable-prefix-caching`; check the installed
version before using flags. Do not enable request logging middleware, persistent
prompt/response stores, external tool calls or telemetry containing content.
Use isolated deployments for tenants requiring stronger in-memory isolation.
Download approved model weights during provisioning; no inference-time
downloads or arbitrary remote model code in strict workloads.

Pipkin cannot inspect or guarantee what the inference service, reverse
proxy, browser, editor, MCP client, terminal emulator or caller's stdout/stderr
capture retains. Do not log request or response bodies, redirect stdout to
persistent files, enable debug capture, or use browser extensions that collect
content. Existing project files are read, not erased. No promise is made to
physically zero heap memory or GPU memory, defeat host inspection, or securely
erase a hard-killed process's RAM. SIGKILL/power failure cannot execute cleanup;
a surviving tmpfs can contain abandoned session files until destroyed. A
private workload tmpfs and whole-cgroup teardown are important.

References: [Linux Landlock](https://docs.kernel.org/userspace-api/landlock.html),
[vLLM engine arguments](https://docs.vllm.ai/en/latest/configuration/engine_args.html).

## Verification

```sh
go test ./...
go build -buildvcs=false -o pipkin ./cmd/pipkin
python3 tests/zdr_smoke.py ./pipkin
```

The smoke drill requires a Linux host meeting the requirements above. It uses
a mock local inference server, checks actual startup, a live conversation,
no-store headers, denied exports, persistent-home isolation and cleanup after
termination. It exits nonzero if the real kernel preflight cannot run; do not
treat such a failure as a verified ZDR deployment.
