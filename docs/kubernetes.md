# Optional Kubernetes compute

Pipkin is local-first. The normal `pipkin`, `model-lab train`, local registry and provider profiles are unchanged. You do not need a cluster, cloud account, kubectl or a remote registry to use Pipkin. This optional CLI backend targets standard Kubernetes workload APIs, including NVKE workload clusters, EKS, GKE, AKS, k3s and self-managed clusters. Compatibility depends on the cluster's GPU, storage, scheduling and permissions; these targets have not been individually certified.

## Choose a cluster

Use an existing kubeconfig and a dedicated trusted namespace. The cluster administrator must provision NVIDIA drivers/device plugin, a GPU node exposing `nvidia.com/gpu`, a dynamically provisioned ReadWriteOnce storage class (or equivalent), and suitable CPU/RAM. The administrator must allow creating Jobs, Pods, Deployments, Services, Secrets and PVCs in the dedicated namespace, including pod logs, exec and port-forward. Discovery additionally needs permission to list nodes and storage classes. Do not use a cluster-admin credential for ordinary work. The pods do not mount a Kubernetes API token. See [GPU scheduling](https://kubernetes.io/docs/tasks/manage-gpus/scheduling-gpus/) and [kubectl setup](https://kubernetes.io/docs/concepts/overview/kubectl/).

Provider setup: obtain the workload kubeconfig from NVKE; for EKS use AWS CLI `aws eks update-kubeconfig`; for GKE use `gcloud container clusters get-credentials`; for AKS use `az aks get-credentials`; for k3s use its authorized kubeconfig with a reachable API endpoint. These steps provision credentials, not GPU infrastructure. Check the provider's GPU node and storage configuration separately.

```bash
make build
kubectl config get-contexts
export PIPKIN_KUBE_CONTEXT=YOUR_CONTEXT
export PIPKIN_KUBE_NAMESPACE=pipkin
# An administrator creates this namespace if it does not exist.
./pipkin model-lab kube discover
```

No context is selected implicitly. Environment variables can instead be replaced by `--context ... --namespace ...` before the subcommand. Discovery is read-only. A namespace is not a security boundary by itself.

## Quickest route: an existing vLLM server

If your cluster already serves vLLM, forward its service:

```bash
kubectl --context "$PIPKIN_KUBE_CONTEXT" -n "$PIPKIN_KUBE_NAMESPACE" \
  port-forward --address 127.0.0.1 svc/vllm 8000:8000
```

In another shell, `curl -fsS http://127.0.0.1:8000/v1/models`. Configure a normal Pipkin vLLM profile with that URL and exact model ID. Requests travel to the cluster even though the local URL is loopback. Treat the destination as remote; authorize transfers explicitly. Existing inference, evaluation, LangGraph and Langfuse work through this profile, subject to server capabilities.

## First training run: bundled ticket demo

Build and push the training image to a registry your nodes can pull from. Set a versioned tag you own, ideally pin the final image by digest. The supplied Dockerfile is a starting CUDA 12.8 training image, independent of vLLM; verify its package and hardware compatibility before use. No host GPU is necessary for the Kubernetes client.

```bash
export PIPKIN_KUBE_TRAIN_IMAGE=YOUR_REGISTRY/pipkin-training:demo-v1
# Authenticate to your registry first.
docker build -f deploy/kubernetes/Dockerfile.training -t "$PIPKIN_KUBE_TRAIN_IMAGE" .
docker push "$PIPKIN_KUBE_TRAIN_IMAGE"
# Choose an approved, GPU-compatible vLLM image supporting non-root execution.
export PIPKIN_KUBE_VLLM_IMAGE=YOUR_REGISTRY_OR_VLLM_IMAGE_WITH_PINNED_TAG
```

Private registry access must already be available to the workload nodes or namespace. Model downloads require network access or cached weights. Use public base weights for this example. The default uses standard LoRA, one NVIDIA GPU, two epochs, rank 4, length 512, a 20 GiB PVC and a two-hour deadline. Add `--qlora` only after validating bitsandbytes for the image. If no default storage class exists, add `--storage-class CLASS`.

```bash
./pipkin model-lab kube train --name ticket-v1 \
  --demo-dir examples/model-lab/ticket-demo
# The first command is a plan only. It makes no cluster changes.
./pipkin model-lab kube train --name ticket-v1 \
  --demo-dir examples/model-lab/ticket-demo --confirm-submit
./pipkin model-lab kube status --name ticket-v1
./pipkin model-lab kube logs --name ticket-v1
```

By default the explicit submission transfers only the three selected schema/training/holdout files (650 KB combined maximum), via a Kubernetes Secret. For larger datasets configure the optional S3 profile below. Secret data is base64-encoded, not inherently encrypted; cluster administrators and authorized users can read it. Use fictional data for the demo, and require encryption at rest and appropriate policies before sending private datasets. The trainer validates the records and independent holdout before training. Custom training accepts `--schema`, `--data`, `--holdout-data` instead of `--demo-dir`. Each run has a unique name. The local record is retained even after cancellation, so choose a fresh name for retries. Creation is not transactional; if a command fails midway, inspect the resources and use a fresh name or explicitly clean up partial resources.

## Fetch, register, and serve

After the Job succeeds, copy its completed run back to your workstation. Do this before serving to avoid cross-node RWO volume attachment conflicts. Use a fresh local path.

```bash
RUN="$PWD/ticket-kube-v1"
./pipkin model-lab kube fetch --name ticket-v1 --output "$RUN"
./pipkin model-lab register --name ticket-kube-v1 --run "$RUN"
./pipkin model-lab kube serve --name ticket-v1 --run "$RUN" --adapter ticket-kube-v1 --confirm-submit
kubectl --context "$PIPKIN_KUBE_CONTEXT" -n "$PIPKIN_KUBE_NAMESPACE" \
  rollout status deployment/pipkin-ticket-v1-serve --timeout=10m
./pipkin model-lab kube forward --name ticket-v1
```

The service is ClusterIP, not a public load balancer, but other cluster workloads may reach it; restrict access with appropriate network policy/authentication for sensitive data. Serving uses the fetched manifest's base model, revision and rank. The deployment requires a GPU and retains the PVC while running. The manifest is checked against the Job's requested model and rank, but the cluster/image must be trusted. Registry registration is local; it is not an assertion of model quality.

In another shell:

```bash
./pipkin model-lab model-ids --base-url http://127.0.0.1:8000/v1 --confirm-send
./pipkin model-lab infer --schema "$PWD/ticket-kube-v1/schema.json" \
  --model ticket-kube-v1 --prompt-file examples/model-lab/ticket-demo/prompt.txt \
  --mode structured --confirm-send
```

Evaluate using the local Model Lab against the forwarded endpoint and the fetched `holdout.jsonl`; test both constrained and unconstrained modes. The demo's 12 holdout examples do not establish production quality. No promotion or provider switch occurs automatically.

## Cleanup and spending

Stopping a port-forward does not stop the deployment. Stop the GPU service explicitly; canceling a Job deletes its Job record and stops its pods, but retains its inputs and volume. Fetch completed artifacts before canceling a successful Job. The input Secret and PVC persist until explicitly deleted. A PVC may also have underlying storage costs and its reclaim policy may retain data after deletion.

```bash
./pipkin model-lab kube stop-serving --name ticket-v1 --confirm-delete
./pipkin model-lab kube clean-inputs --name ticket-v1 --confirm-delete
./pipkin model-lab kube cancel --name ticket-v1 --confirm-delete
./pipkin model-lab kube delete-storage --name ticket-v1 --confirm-delete
```

For partial creation, use `kubectl get job,pvc,secret,deploy,svc` in the dedicated namespace, and remove only the specific Pipkin resources you own. The CLI checks ownership labels before deleting. Kubernetes RBAC remains the actual authorization boundary; labels are not an access-control mechanism.

## Current scope

This is an optional GPU backend (one GPU by default) available through CLI, web and TUI. It reuses the local trainer, schema and output format. It does not install clusters, GPU drivers or storage. Single-node DDP training is available with `--gpus N`; experimental multi-node DDP/FSDP uses Indexed Jobs and RWX storage; a shared multi-user registry remains out of scope. See [Distributed GPU training](distributed-training.md). Cluster discovery and basic workflow are portable, but real GPU, image build, PVC permissions, pod scheduling and vLLM runtime must be verified per target. Run `make test-kubernetes` for offline manifest and consent checks; those do not substitute for a real cluster test.

## Scheduling and permissions on different providers

The optional `deploy/kubernetes/role.yaml` is an example namespaced Role for an administrator to review and bind to the intended user/group. It includes broad read access to Secrets and permission to create Pods in that namespace; use a dedicated namespace and do not bind untrusted users. It grants no cluster-wide privileges. If node or StorageClass listing is denied, discovery still lists permitted namespace resources. The administrator can confirm GPU availability separately.

For GPU pools that are labelled or tainted, append `--node-selector key=value` (repeat for multiple labels) and `--tolerations-json '[{"key":"YOUR_GPU_TAINT","operator":"Exists","effect":"NoSchedule"}]'` to `train` and `serve`. Obtain the actual labels and taints from your administrator. `fetch` also accepts scheduling options for storage topology, but requests no GPU. Use `--image-pull-secret SECRET_NAME` for an existing namespaced registry secret. No secrets or cloud tokens are generated or installed by Pipkin. Training requests one `nvidia.com/gpu` by default; use `--gpus N` to request N on the same node. Serving still requests one GPU; clusters that expose only other resource types or DRA claims are not supported by this backend yet.

## Optional local training container (no Kubernetes)

The same training image can also run directly on a Linux workstation with Docker and NVIDIA Container Toolkit. Stop local vLLM first. This is a convenient alternative to host Python dependency installation; it still needs a suitable host driver. The initial download needs network access. From the repository root:

```bash
docker build -f deploy/kubernetes/Dockerfile.training -t pipkin-training:demo .
mkdir -p "$PWD/.pipkin/container-training"
docker run --rm --gpus all --user "$(id -u):$(id -g)" \
  -e HF_HOME=/artifacts/hf -e PIPKIN_MODEL_LAB_HOME=/artifacts/registry \
  -v "$PWD/examples/model-lab/ticket-demo:/inputs:ro" \
  -v "$PWD/.pipkin/container-training:/artifacts" \
  pipkin-training:demo python /opt/pipkin/model_lab.py train \
  --model Qwen/Qwen2.5-0.5B-Instruct --schema /inputs/schema.json \
  --data /inputs/train.jsonl --holdout-data /inputs/holdout.jsonl \
  --output /artifacts/ticket-v1 --epochs 2 --rank 4 --max-length 512 \
  --accumulation 1 --full-precision
pipkin model-lab register --name ticket-container-v1 \
  --run "$PWD/.pipkin/container-training/ticket-v1"
```

Use a fresh run path on retries. This Dockerfile is supplied but has not been built or GPU-tested in the development environment.

## Guided optional compute (web and terminal)

In the web interface, **Preview plan** shows the planned training or serving operation without submission. **Manage** on a saved job opens its status form with the recorded profile and name. Input cleanup refuses active training, and storage cleanup checks live pod consumers.

Open **Model Lab → Optional compute** (terminal shortcut `M`), then select Local container, Connect a cluster, Train and retrieve, or Serve and clean up. Native Model Lab training remains unchanged. Local container training uses the bundled demo directory by default and a persistent local Hugging Face cache. Build the image first with `make training-image`. This operation requires Docker and GPU support, not Kubernetes or host training dependencies.

```bash
make build
make training-image
./pipkin model-lab kube container-train --demo-dir examples/model-lab/ticket-demo --output "$PWD/ticket-container-v2" --confirm-submit
```

For remote compute, list contexts, save an immutable named profile, and run diagnostics. The UI supports these operations directly. In the CLI:

```bash
./pipkin model-lab kube contexts
./pipkin model-lab kube save-profile --name gpu-lab \
  --cluster-context YOUR_CONTEXT --cluster-namespace pipkin \
  --train-image YOUR_REGISTRY/pipkin-training:VERSION \
  --vllm-image YOUR_VLLM_IMAGE:VERSION
./pipkin model-lab kube --profile gpu-lab doctor
./pipkin model-lab kube --profile gpu-lab train --name ticket-v2 --demo-dir examples/model-lab/ticket-demo
./pipkin model-lab kube --profile gpu-lab train --name ticket-v2 --demo-dir examples/model-lab/ticket-demo --confirm-submit
./pipkin model-lab kube jobs
./pipkin model-lab kube --profile gpu-lab status --name ticket-v2
```

Profiles live in the local Model Lab registry under `compute/`. They store context, namespace, image references, optional kubeconfig path, storage class, node selectors, tolerations, pull secret name and optional S3 configuration, not credentials. Inspect with `kube profiles`; remove a local profile with `kube remove-profile --name gpu-lab --confirm-delete` (this does not remove remote resources). Choose a new profile name to revise configuration. Keep kubeconfig context names unique and stable across clusters. Diagnostics check permissions and list available GPU and storage information when allowed; they do not run a GPU workload.

The persistent dashboard shows the last recorded status, local run path, serving state and S3 URI. Refresh explicitly; it does not poll in the background. Use status, logs, fetch, serve and cleanup for the chosen profile and job. The web tunnel is separate from normal commands; use Stop tunnel when finished. A terminal forward command occupies that shell, so use a second shell for inference. Forwarding remains remote inference even though it presents a loopback endpoint. Closing a tunnel or stopping the web server does not stop the remote deployment. Stop it explicitly.

## Helm bootstrap (optional)

The chart creates namespace-scoped RBAC, not a cluster, GPU operator, controller or inference service. An administrator should review it and supply approved subjects. Example `subjects.yaml`:

```yaml
rbac:
  subjects:
    - kind: User
      name: YOUR_KUBERNETES_USERNAME
      apiGroup: rbac.authorization.k8s.io
```

```bash
helm upgrade --install pipkin-compute deploy/helm/pipkin-compute \
  --kube-context YOUR_CONTEXT --namespace pipkin --create-namespace -f subjects.yaml
make helm-check
```

Without subjects, no RoleBinding is created. Helm uninstall removes chart-managed RBAC, not the Jobs/PVCs created later by Pipkin. Clean up workloads before revoking access.

## Versioned training images

`make training-image TRAINING_IMAGE=YOUR_REGISTRY/pipkin-training:VERSION` builds the training image locally. Push it after authenticating to the registry. `.github/workflows/training-image.yml` builds and checks imports, then publishes release-tag and commit-SHA tags to GHCR when configured and run by the repository owner. No published image is assumed to exist from this checkout. Use a tested tag or immutable digest, and verify actual GPU kernels on the target hardware. This image uses the CUDA 12.8 training runtime independently of the inference image.

## Optional S3 / MinIO artifact transport

For larger training data or remote artifact retention, use a separate versioned profile with an existing private bucket and an approved namespace credential Secret. Install AWS CLI on the client and authenticate using its normal credential chain. The training image contains boto3; the pod receives AWS credentials via the named existing Secret (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN if needed, AWS_DEFAULT_REGION). Use restricted credentials for the run prefix; do not put keys in profile JSON. Workload identity integration is not implemented in this release.

```bash
./pipkin model-lab kube save-profile --name gpu-s3 \
  --cluster-context YOUR_CONTEXT --cluster-namespace pipkin \
  --train-image YOUR_REGISTRY/pipkin-training:VERSION --vllm-image YOUR_VLLM_IMAGE:VERSION \
  --s3-uri s3://YOUR_BUCKET/pipkin-runs --s3-secret pipkin-s3-credentials
```

For MinIO, also set `--s3-endpoint https://YOUR_HOST_ENDPOINT` and, if different inside the cluster, `--s3-pod-endpoint https://YOUR_CLUSTER_ENDPOINT`. Configure AWS CLI path-style addressing if required. Use trusted TLS certificates. Both the workstation and cluster must be able to access their respective endpoints.

Train as usual with `--profile gpu-s3`. A unique object prefix is recorded locally. Pipkin uploads only the selected inputs after confirmation; the worker verifies their hashes, trains on the GPU and uploads the completed run (including checkpoints) with an inventory written last. PVC storage still serves as working storage and for vLLM. Fetch a completed object-store copy without contacting Kubernetes:

```bash
./pipkin model-lab kube --profile gpu-s3 fetch --name ticket-v2 --output ./ticket-s3-v2 --from-s3
./pipkin model-lab register --name ticket-s3-v2 --run ./ticket-s3-v2
```

Use the actual job name from your S3 submission. Retrieval verifies file hashes and refuses unsafe paths or existing output directories. Hashes are integrity checks, not signatures; trust the store and worker. Partial uploads may remain after errors; manage retention and delete objects using the storage administrator's policies. S3 copies are not removed by PVC cleanup. For confidential data configure encryption, access control and lifecycle policies before submission.
