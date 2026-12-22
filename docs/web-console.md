# Pipkin Web Console

Start a workspace with `pipkin --web .` and open the local URL printed in the terminal. The root URL retains the delivery interface; select Overview for the operations dashboard. The console is a **local, single-operator application**, not an authenticated multi-tenant service. Do not publish the listener or expose it through a public tunnel.

## Configure models and workflows

1. Open Model catalogue. Refresh published metadata explicitly, or discover models using a configured provider route. Create a named profile for each model you intend to use.
2. Open Budgets & routing. Create or edit provider profiles, select saved defaults, and clone an agent workflow if you want independent routing. Credentials stay in environment variables; the form accepts their variable names, never their secret values. Exported overrides still take precedence over saved defaults.
3. Assign named provider profiles to individual stages. An empty route inherits the delivery provider. Saving the stage form normalises kind-level routes to exact stage names.
4. Set cumulative token, call and estimated USD limits. Zero means unlimited for saved limits. Explicit model prices are USD per million tokens, including cache reads and writes. Catalogue price estimates require `PIPKIN_TRUST_CATALOG_PRICES=1` in the trusted environment, exact matches and fresh supported flat rates. Unknown pricing is not free. Use verified manual prices for tiered or negotiated rates.

## Run an experiment

1. Open Experiments and choose fixture files from the current workspace. Hidden files and credential files are excluded. Enter a prompt and choose single delivery or agentic workflow.
2. Pick two to four named routes and, for agentic tasks, workflow profiles. Set repetitions, seed and per-workflow and experiment-wide token, call and estimated monetary limits. Optional exact file-content and deletion checks evaluate output without executing generated code.
3. Preview: Pipkin freezes the selected files and prompt locally and resolves routes and limits without contacting inference providers. Inspect the preview, then explicitly approve the model calls. Changes to saved configuration or resolved routes invalidate approval. Subsequent changes to the live source do not change the approved fixture.
4. Watch trial status and compare quality, provider-reported tokens, cache reads/writes, estimated cost, failures, retries and duration. Download the JSON report for deeper analysis. Trials never apply changes to the live workspace. Missing metrics are labelled unknown; cost estimates are not invoices.
5. Cancel when necessary. Cancellation prevents further work but cannot reverse usage already incurred. One experiment may run per server; interrupted jobs are not automatically resumed. Records are stored privately below the output directory, scoped by workspace. The guided browser form supports one task and up to four arms; the CLI benchmark spec supports larger multi-task experiments (see [experiments](experiments.md)).

## Overview and delivery review

Overview aggregates the latest 200 workspace deliveries, excluding experiment fixtures. Experiment usage is reported separately. Older jobs may lack call ledgers. Inspect the delivery review to see actual stage routes, token and cost records and effective workflow limits. Model Lab retains its own administrative tools and must still be enabled explicitly for execution.

## Verification

Run `go test ./...`, `go vet ./...`, and `make hardening-check`. The optional Playwright smoke test is `python3 tests/browser_smoke.py ./pipkin`; use `PIPKIN_BROWSER_RENDER_ONLY=1` for offline rendering and `PIPKIN_BROWSER_SCREENSHOTS=/path/to/screens` to capture desktop and mobile views. The mock-provider web tests exercise preview, approval, frozen input, scoped records, output quality and exact call ceilings. Live provider billing and deployment security still require operator validation.

### Import project files

On the delivery page, upload a ZIP, individual files, or a directory (16 MiB upload, 32 MiB expanded, 8 MiB per file, 1,000 entries). Each import creates a separate project folder; no existing files are overwritten. Remove protected paths such as `.git`, `.env` and private keys before creating the archive. In Tunnelbun's ZDR web session, imports live inside Pipkin's confined tmpfs session, not the caller's `/tmp/workspace`. For other ZDR web deployments, set `PIPKIN_ZDR_WEB_IMPORT=1` to select an empty session workspace instead of browsing the original read-only workspace. Files disappear on session retirement. Use the project controls to download the current contents or remove the imported tree. Previous delivery snapshots remain until session expiry (standard mode retains them). Approve and copy changes to the imported ZDR project, or download an explicit approved-changes ZIP containing replacement files and a deletion manifest. Browser downloads may persist on the client; no new persistent server write is enabled. The CLI and MCP apply restrictions are unchanged.
