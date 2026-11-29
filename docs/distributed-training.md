# Distributed GPU training

Pipkin supports DDP adapter training on native Linux, local Docker and GPU-enabled Kubernetes. Experimental multi-node and FSDP options are described below. It defaults to one GPU. No cluster, object store or account is required for native execution. Use multiple GPUs only when you want higher training throughput and your model fits on each GPU independently.

## First run

Start from the repository root. Build Pipkin and install its training dependencies in an isolated environment with a compatible CUDA-enabled PyTorch build. See [Quickstart](../QUICKSTART.md#6-fine-tuning-demo-cuda). Stop vLLM or other GPU-intensive jobs first. Check visible GPU count and NCCL availability using `pipkin model-lab doctor --training --full-precision` (for standard LoRA). Two or more GPUs require NCCL. The doctor reports `gpu_count` and `nccl`; these are capability checks, not proof that an NCCL collective works. GPU count refers to devices visible to the process, not all GPUs installed on the machine.

```sh
make build
./pipkin model-lab doctor --training --full-precision
DEMO="$PWD/examples/model-lab/ticket-demo"
RUN="$PWD/ticket-ddp-$(date +%s)"
./pipkin model-lab train --model Qwen/Qwen2.5-0.5B-Instruct \
  --schema "$DEMO/schema.json" --data "$DEMO/train.jsonl" \
  --holdout-data "$DEMO/holdout.jsonl" --output "$RUN" \
  --gpus 2 --epochs 2 --rank 4 --max-length 512 --accumulation 1 --full-precision
```

Use `--gpus 1` or omit it for your first run on a one-GPU machine. To choose native devices, prefix the training command with `CUDA_VISIBLE_DEVICES=0,1` (adjust to your hardware). Devices are renumbered within the process. Omit `--full-precision` to use QLoRA only if your bitsandbytes wheel provides functional NF4 kernels for your PyTorch CUDA runtime. The demo is for learning the lifecycle, not evidence of model quality or throughput.

After completion, inspect `manifest.json` (`status: complete`, `parallelism: ddp`, `world_size: 2`, `effective_batch_size: 2`), then register the run and serve it like an ordinary adapter. The number of training GPUs does not determine the number required for inference. The same untouched holdout and promotion gates apply. Do not promote using the tiny demo holdout.

```sh
NAME="ticket-ddp-$(date +%s)"
./pipkin model-lab register --name "$NAME" --run "$RUN"
./pipkin model-lab serve-command --name "$NAME" --max-model-len 2048
```

## Local Docker

Build a new training image from this checkout; older images do not understand the new GPU count argument. Requires Docker and NVIDIA Container Toolkit, but no host training Python environment or Kubernetes cluster.

```sh
make training-image
./pipkin model-lab kube container-train --demo-dir examples/model-lab/ticket-demo \
  --output "$PWD/ticket-container-ddp-$(date +%s)" --gpus 2 --confirm-submit
```

The container requests two GPUs and provides 2 GiB of shared memory for interprocess communication. Increase shared memory by modifying the container launch configuration if your workload requires more.

## Kubernetes

Follow [Kubernetes setup](kubernetes.md) to configure an approved profile and build/publish a new training image. The cluster must have **one schedulable node** with at least the requested free GPUs, appropriate CPU/RAM, storage and working NCCL communication. Two nodes with one GPU each cannot satisfy a two-GPU job. No multi-node networking configuration or distributed training operator is required. The Job requests GPU resources together in one pod, sizes RAM and CPU requests with GPU count, and mounts memory-backed `/dev/shm` for NCCL. Use a new job name for each run.

```sh
./pipkin model-lab kube --profile gpu-lab doctor
./pipkin model-lab kube --profile gpu-lab train --name ticket-ddp-v1 \
  --demo-dir examples/model-lab/ticket-demo --gpus 2
# Review the plan before creating billable resources:
./pipkin model-lab kube --profile gpu-lab train --name ticket-ddp-v1 \
  --demo-dir examples/model-lab/ticket-demo --gpus 2 --confirm-submit
./pipkin model-lab kube --profile gpu-lab status --name ticket-ddp-v1
./pipkin model-lab kube --profile gpu-lab logs --name ticket-ddp-v1
./pipkin model-lab kube --profile gpu-lab fetch --name ticket-ddp-v1 \
  --output "$PWD/ticket-ddp-remote-v1"
```

S3/MinIO staging and retrieval use the same run format and do not change the distributed training topology. The worker uploads only after training completes. Inspect pod events if a Job remains pending. Cancel the Job and release storage explicitly when no longer required. The default inference deployment still requests one GPU.

## Web and terminal

In Model Lab (`M` in the terminal), open Fine-tune and serve → Train adapter, or Optional compute → Local container / Train and retrieve. Set **GPUs on this machine** or **GPUs on one node** to the desired count. Leave it at one on an ordinary workstation. The remote jobs table records the requested number; that is not live utilisation or proof of scheduling.

## How it works

For multiple GPUs, Pipkin launches a single-node `torch.distributed.run` supervisor with one worker per GPU, no automatic restarts and a standalone rendezvous. Each worker uses its own CUDA device; the existing TRL/Accelerate trainer distributes batches and synchronizes gradients through NCCL. The parent owns the training lock and exclusive output directory. Only rank zero writes the dataset snapshot, tokenizer and final manifest. Trainer checkpoint/model saving follows its main-process semantics. The parent commits the final status only after every worker has successfully exited and the required adapter files exist. A failed launcher marks the run failed; forced termination may leave an incomplete status, which is not registrable. Retries require fresh paths. There is no automatic resume or GPU sharing scheduler.

The effective global batch is `GPU count × gradient accumulation × per-device batch` (the per-device batch is currently one). For comparisons, keep effective batch and training budget consistent; distributed sampling can repeat final examples to balance ranks, and communication overhead can make small runs slower. DDP is intended for throughput, not increased model capacity. Use homogeneous GPUs where possible. CPU-only checks validate launcher plumbing, not CUDA/NCCL, PEFT, QLoRA or GPU performance.

## Verification

`make test-model-lab` includes mocked distributed launcher success/failure, allocation, and output protection tests. `make test-kubernetes` checks manifests and consent. `make test-distributed-runtime` runs a genuine two-process CPU/Gloo collective with PyTorch, useful even without a GPU. Actual distributed LoRA and QLoRA, Docker GPU execution and Kubernetes scheduling must be verified on the target hardware before relying on this feature in production. Automated recovery remains out of scope; multi-node and FSDP are experimental and require real hardware verification.

## Multi-node training and FSDP (experimental)

Use `--parallelism ddp` (default) for throughput when the model fits on each GPU, or `--parallelism fsdp --full-precision` for fully sharded, unquantized LoRA. FSDP shards parameters, gradients and optimizer state across workers; it uses transformer-block auto-wrapping, activation checkpointing and a consolidated adapter export. It does not guarantee that an arbitrarily large model fits: each process loads base weights in host RAM before sharding and rank zero needs sufficient RAM for the consolidated state. FSDP currently disables intermediate checkpoint saves and does not support QLoRA or resumption. See the [Transformers FSDP options](https://huggingface.co/docs/transformers/v4.57.1/en/main_classes/trainer).

### Native hosts

For two trusted Linux hosts, each with one visible GPU, install the same Pipkin checkout and training environment on both. Mount the same writable shared filesystem at the same path, including the demo files. Use identical settings, immutable model revision and a fresh output path/run ID. Allow private TCP rendezvous and NCCL peer traffic between hosts; do not expose the rendezvous port to the Internet. Start rank 0 on the first host and rank 1 on the second (set `RANK_ON_HOST` accordingly):

```sh
DEMO=/shared/pipkin/examples/model-lab/ticket-demo
RUN=/shared/runs/ticket-fsdp-v1
RANK_ON_HOST=0 # use 1 on the second host
pipkin model-lab train --model Qwen/Qwen2.5-0.5B-Instruct \
  --schema "$DEMO/schema.json" --data "$DEMO/train.jsonl" \
  --holdout-data "$DEMO/holdout.jsonl" --output "$RUN" \
  --nodes 2 --gpus 1 --node-rank "$RANK_ON_HOST" \
  --master-addr gpu-host-0 --master-port 29500 --run-id ticket-fsdp-v1 \
  --parallelism fsdp --full-precision --epochs 2 --rank 4 --max-length 512 --accumulation 1
```

Replace `gpu-host-0` with the private DNS name/IP of rank zero. Use a distinct run ID/path and port for concurrent runs; reserve GPUs manually. All nodes must participate concurrently; failure is not elastic. Rank zero owns the manifest and waits for all launchers to exit before marking complete. If a host disappears, cancel remaining launchers and use a fresh output path. Local Docker supports single-host FSDP with `--gpus 2 --parallelism fsdp`; orchestrate multiple hosts via the native or Kubernetes paths instead.

### Kubernetes across nodes

Use a current training image built from this checkout. You need a namespace with two or more schedulable GPU nodes, private pod-to-pod NCCL networking, a compatible **ReadWriteMany** storage class (e.g. a configured shared filesystem), sufficient host RAM, and existing compute profile. GPU count is per node, not total. Preview before submission:

```sh
pipkin model-lab kube --profile gpu-lab train --name ticket-fsdp-v1 \
  --demo-dir examples/model-lab/ticket-demo --nodes 2 --gpus 1 \
  --parallelism fsdp --storage-class YOUR_RWX_CLASS
# repeat with --confirm-submit after reviewing the plan
pipkin model-lab kube --profile gpu-lab status --name ticket-fsdp-v1
pipkin model-lab kube --profile gpu-lab logs --name ticket-fsdp-v1
pipkin model-lab kube --profile gpu-lab fetch --name ticket-fsdp-v1 --output ./ticket-fsdp-v1
pipkin model-lab kube --profile gpu-lab clean-rendezvous --name ticket-fsdp-v1 --confirm-delete
```

The Indexed Job schedules one pod per distinct host, sets rank from its completion index, and uses a headless Service with unpublished-to-public-network DNS for rendezvous. A shared volume holds the run; S3 is optional transport and rank zero alone publishes the completed inventory. A job must be Complete, not merely have one successful pod, before PVC retrieval or serving. No automatic retry, autoscaling, RDMA provisioning or gang scheduler is included. Pending pods may hold partial GPU allocations until the deadline. Cancel explicitly if necessary. Clean up rendezvous, inputs, serving and storage separately. For web/TUI choose Optional compute → Train on Kubernetes, set Nodes, GPUs per node, Parallelism and the shared storage class. Native multi-host setup is CLI-only. See [Indexed Jobs](https://kubernetes.io/docs/tasks/job/job-with-pod-to-pod-communication/).

### Release gate

Offline unit tests verify topology, launcher arguments, manifest generation and partial-job rejection. Actual multi-node NCCL, FSDP/PEFT export, RWX permissions, S3 and vLLM adapter inference must be validated on a real GPU cluster. Do not treat offline tests as production certification.
