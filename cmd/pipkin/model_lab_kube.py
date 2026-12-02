"""Opt-in Kubernetes execution via the user's existing kubectl credentials."""
import argparse
import base64
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import hashlib
import fcntl
import uuid
from urllib.parse import urlsplit
from datetime import datetime, timezone
from pathlib import Path

LABEL = {'app.kubernetes.io/managed-by': 'pipkin-model-lab'}
BASE = 'Qwen/Qwen2.5-0.5B-Instruct'


def name(value):
    if not re.fullmatch(r'[a-z][a-z0-9-]{0,39}', value) or value.endswith('-'):
        raise argparse.ArgumentTypeError(
            'use 1–40 lowercase DNS characters, starting with a letter')
    return 'pipkin-' + value


def obj(kind, api, n, spec=None, **fields):
    out = dict(apiVersion=api, kind=kind, metadata=dict(
        name=n, labels=LABEL.copy()), **fields)
    if spec is not None:
        out['spec'] = spec
    return out


def kubectl(a, *args, data=None, capture=False):
    cmd = ['kubectl']
    if getattr(a, 'kubeconfig', None):
        cmd += ['--kubeconfig', a.kubeconfig]
    cmd += ['--context', a.context, '--namespace', a.namespace]
    if args[0] not in ('port-forward', 'logs', 'cp', 'wait', 'delete'):
        cmd += ['--request-timeout=30s']
    cmd += list(args)
    return subprocess.run(cmd, input=json.dumps(data) if data is not None else None,
                          text=True, check=True, stdout=subprocess.PIPE if capture else None).stdout


def owned(a, kind, n):
    item = json.loads(kubectl(a, 'get', kind, n, '-o', 'json', capture=True))
    if item['metadata'].get('labels', {}).get('app.kubernetes.io/managed-by') != LABEL['app.kubernetes.io/managed-by']:
        raise ValueError(
            'refusing to operate on a resource not managed by Pipkin')
    verify_run_identity(a, item)
    return item


def verify_run_identity(a, item):
    if a is None:
        return
    record = job_path(a)
    if not record.exists():
        return
    run_id = json.loads(record.read_text()).get('run_id')
    if run_id and item.get('metadata', {}).get('annotations', {}).get('pipkin.dev/run-id') != run_id:
        raise ValueError(
            'remote resource identity differs from saved run; refusing operation')


def podspec(container, volumes, restart='Never', options=None):
    pod = dict(restartPolicy=restart, automountServiceAccountToken=False,
               securityContext={'runAsNonRoot': True, 'runAsUser': 1000, 'runAsGroup': 1000,
                                'fsGroup': 1000, 'seccompProfile': {'type': 'RuntimeDefault'}},
               containers=[dict(container, securityContext={'allowPrivilegeEscalation': False, 'capabilities': {'drop': ['ALL']}})], volumes=volumes)
    if options is not None:
        selectors = getattr(options, 'node_selector', [])
        if selectors:
            if any('=' not in x or not x.split('=', 1)[0] for x in selectors):
                raise ValueError('node selectors must be KEY=VALUE')
            pod['nodeSelector'] = dict(x.split('=', 1) for x in selectors)
        tolerations = getattr(options, 'tolerations_json', None)
        if tolerations:
            vals = json.loads(tolerations)
            if not isinstance(vals, list) or not all(isinstance(x, dict) for x in vals):
                raise ValueError('tolerations must be a JSON array of objects')
            pod['tolerations'] = vals
        secret = getattr(options, 'image_pull_secret', None)
        if secret:
            pod['imagePullSecrets'] = [{'name': secret}]
    return pod


def pvcvol(n):
    return {'name': 'artifacts', 'persistentVolumeClaim': {'claimName': n}}


def gpu_count(value):
    count = int(value)
    if not 1 <= count <= 64:
        raise argparse.ArgumentTypeError('GPU count must be between 1 and 64')
    return count


def training(a):
    gpus = gpu_count(getattr(a, 'gpus', 1))
    nodes = gpu_count(getattr(a, 'nodes', 1))
    parallelism = getattr(a, 'parallelism', 'ddp')
    if parallelism == 'fsdp' and (a.qlora or nodes*gpus < 2):
        raise ValueError(
            'FSDP requires unquantized LoRA and at least two total GPUs')
    if nodes > 1 and not a.storage_class:
        raise ValueError(
            'multi-node requires an explicit ReadWriteMany storage class')
    if a.rank < 1 or a.max_length < 32 or not math.isfinite(a.epochs) or a.epochs <= 0 or a.deadline < 1:
        raise ValueError('invalid training parameters')
    if a.demo_dir:
        if any((a.schema, a.data, a.holdout_data)):
            raise ValueError('choose demo directory OR explicit inputs')
        a.schema, a.data, a.holdout_data = (
            str(Path(a.demo_dir)/f) for f in ('schema.json', 'train.jsonl', 'holdout.jsonl'))
    if not all((a.schema, a.data, a.holdout_data)):
        raise ValueError('provide --demo-dir or all three input files')
    inputs = {k: Path(v).resolve() for k, v in [
        ('schema.json', a.schema), ('train.jsonl', a.data), ('holdout.jsonl', a.holdout_data)]}
    if not all(x.is_file() for x in inputs.values()):
        raise ValueError('training inputs must be regular files')
    n = a.name
    s3 = getattr(a, 's3_uri', None)
    if s3:
        validate_s3(s3, a.s3_endpoint, a.s3_secret)
        a.s3_run = s3.rstrip('/')+'/'+n+'-'+uuid.uuid4().hex
        a.s3_inputs = inputs
        hashes = {k: digest(v) for k, v in inputs.items()}
        a.s3_hashes = hashes
    else:
        if sum(x.stat().st_size for x in inputs.values()) > 650_000:
            raise ValueError(
                'Secret staging limited to 650 KB; configure an S3 compute profile for larger datasets')
        data = {k: v.read_bytes() for k, v in inputs.items()}
        if sum(map(len, data.values())) > 650_000:
            raise ValueError('Secret staging limited to 650 KB')
        secret = obj('Secret', 'v1', n, data={k: base64.b64encode(
            v).decode() for k, v in data.items()}, type='Opaque')
    storage = {'accessModes': ['ReadWriteMany' if nodes > 1 else 'ReadWriteOnce'], 'resources': {
        'requests': {'storage': a.storage}}}
    if a.storage_class:
        storage['storageClassName'] = a.storage_class
    pvc = obj('PersistentVolumeClaim', 'v1', n, storage)
    command = ['python', '/opt/pipkin/model_lab.py', 'train', '--model', a.model, '--revision', a.revision, '--schema', '/inputs/schema.json', '--data', '/inputs/train.jsonl', '--holdout-data',
               '/inputs/holdout.jsonl', '--output', '/artifacts/run', '--rank', str(a.rank), '--epochs', str(a.epochs), '--max-length', str(a.max_length), '--accumulation', '1', '--gpus', str(gpus)]
    if parallelism != 'ddp':
        command += ['--parallelism', parallelism]
    if nodes > 1:
        command += ['--nodes', str(nodes), '--master-addr',
                    n+'-0.'+n+'-rdzv', '--run-id', uuid.uuid4().hex]
    if not a.qlora:
        command.append('--full-precision')
    c = dict(name='train', image=a.image, command=command, resources={'limits': {'nvidia.com/gpu': gpus, 'memory': f'{16*gpus}Gi'}, 'requests': {'cpu': str(2*gpus), 'memory': f'{4*gpus}Gi'}}, env=[
             {'name': 'HF_HOME', 'value': '/artifacts/hf'}, {'name': 'PIPKIN_MODEL_LAB_HOME', 'value': '/artifacts/registry'}], volumeMounts=[{'name': 'artifacts', 'mountPath': '/artifacts'}, {'name': 'inputs', 'mountPath': '/inputs', 'readOnly': True}])
    volumes = [pvcvol(n)]
    if gpus * nodes > 1:
        volumes.append({'name': 'shm', 'emptyDir': {
                       'medium': 'Memory', 'sizeLimit': '2Gi'}})
        c['volumeMounts'].append({'name': 'shm', 'mountPath': '/dev/shm'})
    if s3:
        c['command'] = ['python', '/opt/pipkin/model_lab_s3.py', '--uri', a.s3_run, '--endpoint',
                        getattr(a, 's3_pod_endpoint', None) or a.s3_endpoint or '', '--hashes', json.dumps(hashes), '--', *command]
        c['volumeMounts'][1] = {'name': 'inputs', 'mountPath': '/inputs'}
        volumes.append({'name': 'inputs', 'emptyDir': {}})
        c['envFrom'] = [{'secretRef': {'name': a.s3_secret}}]
    else:
        volumes.append({'name': 'inputs', 'secret': {'secretName': n}})
    labels = LABEL.copy()
    extra = {}
    if nodes > 1:
        labels['pipkin-training-run'] = n
        c['env'].append({'name': 'PIPKIN_NODE_RANK', 'valueFrom': {'fieldRef': {
                        'fieldPath': "metadata.annotations['batch.kubernetes.io/job-completion-index']"}}})
        c['ports'] = [{'containerPort': 29500, 'name': 'rendezvous'}]
        extra = {'completionMode': 'Indexed',
                 'completions': nodes, 'parallelism': nodes}
    pod = podspec(c, volumes, options=a)
    services = []
    if nodes > 1:
        pod['subdomain'] = n+'-rdzv'
        pod['affinity'] = {'podAntiAffinity': {'requiredDuringSchedulingIgnoredDuringExecution': [
            {'labelSelector': {'matchLabels': {'pipkin-training-run': n}}, 'topologyKey': 'kubernetes.io/hostname'}]}}
        services.append(obj('Service', 'v1', n+'-rdzv', {'clusterIP': 'None', 'publishNotReadyAddresses': True, 'selector': {
                        'pipkin-training-run': n}, 'ports': [{'port': 29500, 'targetPort': 29500}]}))
    job = obj('Job', 'batch/v1', n, {'backoffLimit': 0, 'activeDeadlineSeconds': a.deadline,
              **extra, 'template': {'metadata': {'labels': labels}, 'spec': pod}})
    return ([] if s3 else [secret])+[pvc]+services+[job]


def job_terminal(j):
    return any(c.get('type') in ('Complete', 'Failed') and c.get('status') == 'True' for c in j.get('status', {}).get('conditions', []))


def job_succeeded(j):
    return any(c.get('type') == 'Complete' and c.get('status') == 'True' for c in j.get('status', {}).get('conditions', []))


def require_stopped_training(a):
    raw = kubectl(a, 'get', 'job', a.name,
                  '--ignore-not-found=true', '-o', 'json', capture=True)
    if not raw.strip():
        return  # absent (e.g. explicitly cancelled)
    j = json.loads(raw)
    if j['metadata'].get('labels', {}).get('app.kubernetes.io/managed-by') != LABEL['app.kubernetes.io/managed-by']:
        raise ValueError('refusing cleanup while an unmanaged Job exists')
    verify_run_identity(a, j)
    if not job_terminal(j):
        raise ValueError(
            'training is still active; wait for completion or cancel it first')


def serving(a):
    n = a.name+'-serve'
    labels = dict(LABEL, **{'app.kubernetes.io/name': n})
    c = dict(name='vllm', image=a.image, command=['vllm', 'serve', a.model, '--revision', a.revision, '--host', '0.0.0.0', '--port', '8000', '--dtype', 'half', '--max-model-len', str(a.max_model_len), '--max-num-seqs', '1', '--enforce-eager', '--enable-lora', '--lora-modules', a.adapter+'=/artifacts/run/adapter', '--max-lora-rank', str(a.rank)], env=[{'name': 'HOME', 'value': '/tmp'}, {
             'name': 'HF_HOME', 'value': '/artifacts/hf'}, {'name': 'VLLM_USE_FLASHINFER_SAMPLER', 'value': '0'}], ports=[{'containerPort': 8000}], resources={'limits': {'nvidia.com/gpu': 1, 'memory': '16Gi'}, 'requests': {'cpu': '2', 'memory': '4Gi'}}, volumeMounts=[{'name': 'artifacts', 'mountPath': '/artifacts'}], readinessProbe={'httpGet': {'path': '/health', 'port': 8000}, 'periodSeconds': 10, 'failureThreshold': 3})
    d = obj('Deployment', 'apps/v1', n, {'replicas': 1, 'strategy': {'type': 'Recreate'}, 'selector': {
            'matchLabels': labels}, 'template': {'metadata': {'labels': labels}, 'spec': podspec(c, [pvcvol(a.name)], 'Always', options=a)}})
    s = obj('Service', 'v1', n, {'type': 'ClusterIP', 'selector': labels, 'ports': [
            {'port': 8000, 'targetPort': 8000}]})
    return [d, s]


def create(a, items):
    record = job_path(a)
    run_id = json.loads(record.read_text()).get(
        'run_id') if record.exists() else None
    for item in items:
        if run_id:
            item['metadata'].setdefault('annotations', {})[
                'pipkin.dev/run-id'] = run_id
        kubectl(a, 'create', '-f', '-', data=item)


def compute_root():
    root = Path(os.environ.get('PIPKIN_MODEL_LAB_HOME', str(
        Path.home()/'pipkin/model-lab'))).expanduser() / 'compute'
    root.mkdir(parents=True, exist_ok=True, mode=0o700)
    return root


def profile_path(n):
    name(n)
    return compute_root() / ('profile-'+n+'.json')


def write_record(path, value, exclusive=False):
    with tempfile.NamedTemporaryFile(mode='w', dir=path.parent, delete=False) as f:
        json.dump(value, f, indent=2)
        tmp = f.name
    try:
        if exclusive:
            os.link(tmp, path)
        else:
            os.replace(tmp, path)
    finally:
        Path(tmp).unlink(missing_ok=True)


def job_path(a):
    key = hashlib.sha256(
        (a.context+'\0'+a.namespace+'\0'+a.name).encode()).hexdigest()
    return compute_root()/('job-'+key+'.json')


def record_job(a, status, exclusive=False, **extra):
    path = job_path(a)
    # Serialize read/modify/write across local CLI, TUI and web processes.
    with open(path.with_suffix('.lock'), 'a', opener=lambda p, flags: os.open(p, flags, 0o600)) as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        value = json.loads(path.read_text()) if path.exists() else {}
        value.update(context=a.context, namespace=a.namespace, name=a.name.removeprefix(
            'pipkin-'), status=status, updated=datetime.now(timezone.utc).isoformat())
        if getattr(a, "profile", None):
            value["profile"] = a.profile
        value.update(extra)
        if getattr(a, 's3_run', None):
            value.update(s3_run=a.s3_run, s3_endpoint=a.s3_endpoint)
        write_record(path, value, exclusive)


def digest(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for chunk in iter(lambda: f.read(1024*1024), b''): h.update(chunk)
    return h.hexdigest()


def validate_s3(uri, endpoint, secret):
    u = urlsplit(uri)
    if u.scheme != 's3' or not re.fullmatch(r'[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]', u.netloc) or u.query or u.fragment or not re.fullmatch(r'/[A-Za-z0-9_./-]*', u.path) or any(x in ('.', '..') for x in u.path.split('/')):
        raise ValueError(
            'S3 root must be s3://bucket/prefix with a safe prefix')
    if endpoint:
        e = urlsplit(endpoint)
        if e.scheme not in ('http', 'https') or not e.hostname or e.username or e.password or e.query or e.fragment:
            raise ValueError(
                'S3 endpoint must be an HTTP(S) URL without credentials')
    if not secret or not re.fullmatch(r'[a-z0-9][a-z0-9.-]*', secret):
        raise ValueError(
            'S3 requires the name of an existing Kubernetes credential Secret')


def aws_copy(endpoint, src, dst):
    cmd = ['aws']
    if endpoint:
        cmd += ['--endpoint-url', endpoint]
    subprocess.run(cmd+['s3', 'cp', str(src), str(dst),
                   '--only-show-errors'], check=True)


def stage_s3(a):
    for name, path in a.s3_inputs.items():
        aws_copy(a.s3_endpoint, path, a.s3_run+'/inputs/'+name)


def fetch_s3(a):
    output = Path(a.output).resolve()
    if output.exists():
        raise ValueError('choose a fresh output directory')
    record = json.loads(job_path(a).read_text())
    uri = record.get('s3_run')
    endpoint = record.get('s3_endpoint')
    if not uri:
        raise ValueError('no S3 run recorded; use PVC fetch instead')
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='.pipkin-fetch-', dir=output.parent) as temp:
        target = Path(temp)/'run'
        target.mkdir(mode=0o700)
        inv = Path(temp)/'inventory.json'
        aws_copy(endpoint, uri+'/inventory.json', inv)
        if inv.stat().st_size > 8*1024*1024:
            raise ValueError('S3 inventory too large')
        entries = json.loads(inv.read_text())
        if not isinstance(entries, dict) or len(entries) > 10000 or not {'manifest.json', 'schema.json', 'train.jsonl', 'holdout.jsonl'} <= entries.keys() or not any(k.startswith('adapter/') for k in entries):
            raise ValueError('incomplete S3 run inventory')
        for relative, sha in entries.items():
            parts = relative.split('/')
            if not all(re.fullmatch(r'[A-Za-z0-9_.-]+', x) and x not in ('.', '..') for x in parts) or not isinstance(sha, str) or not re.fullmatch(r'[a-f0-9]{64}', sha):
                raise ValueError('unsafe S3 inventory entry')
            dest = target.joinpath(*parts)
            dest.parent.mkdir(parents=True, exist_ok=True)
            aws_copy(endpoint, uri+'/run/'+relative, dest)
            if digest(dest) != sha:
                raise ValueError('S3 integrity check failed: '+relative)
        if json.loads((target/'manifest.json').read_text()).get('status') != 'complete':
            raise ValueError('incomplete S3 run')
        if output.exists():
            raise ValueError('output appeared during fetch')
        target.rename(output)
    record_job(a, record.get('status', 'succeeded'), local_run=str(output))
    print('Verified S3 run fetched; register it locally.')


def diagnostics(a):
    checks = [(verb, resource) for resource in ('jobs', 'persistentvolumeclaims', 'secrets', 'deployments', 'services', 'pods') for verb in (
        'get', 'create', 'delete')] + [('list', 'pods'), ('list', 'jobs'), ('create', 'pods/exec'), ('create', 'pods/portforward'), ('get', 'pods/log')]
    results = {}
    for verb, resource in checks:
        try:
            results[verb+' '+resource] = kubectl(
                a, 'auth', 'can-i', verb, resource, capture=True).strip() == 'yes'
        except subprocess.CalledProcessError:
            results[verb+' '+resource] = False
    print(json.dumps(results, indent=2))
    for query in (('nodes', '-o', 'custom-columns=NAME:.metadata.name,GPU:.status.allocatable.nvidia\\.com/gpu'), ('storageclass',)):
        try:
            kubectl(a, 'get', *query)
        except subprocess.CalledProcessError:
            print('Cluster-wide ' +
                  query[0]+' visibility unavailable; ask administrator.')
    if not all(results.values()):
        raise ValueError('one or more namespace permissions unavailable')


def container_train(a):
    gpus = gpu_count(getattr(a, 'gpus', 1))
    if getattr(a, 'parallelism', 'ddp') == 'fsdp' and (a.qlora or gpus < 2):
        raise ValueError(
            'FSDP requires unquantized LoRA and at least two GPUs')
    demo = Path(a.demo_dir).resolve()
    output = Path(a.output).resolve()
    for filename in ('schema.json', 'train.jsonl', 'holdout.jsonl'):
        if not (demo/filename).is_file():
            raise ValueError('missing '+filename)
    if output.exists():
        raise ValueError('choose a fresh output directory')
    if not a.image:
        raise ValueError('training image required')
    if a.rank < 1 or a.max_length < 32 or not math.isfinite(a.epochs) or a.epochs <= 0:
        raise ValueError('invalid training parameters')
    if not a.confirm_submit:
        print(
            f'Plan: local Docker training using {gpus} GPU(s), read-only dataset, output '+str(output))
        return
    output.parent.mkdir(parents=True, exist_ok=True)
    cmd = ['docker', 'run', '--rm', '--gpus', str(gpus), '--shm-size', '2g', '--user', f'{os.getuid()}:{os.getgid()}', '--mount', f'type=bind,source={demo},target=/inputs,readonly', '--mount', f'type=bind,source={output.parent},target=/output', a.image, 'python', '/opt/pipkin/model_lab.py', 'train',
           '--model', a.model, '--schema', '/inputs/schema.json', '--data', '/inputs/train.jsonl', '--holdout-data', '/inputs/holdout.jsonl', '--output', '/output/'+output.name, '--epochs', str(a.epochs), '--rank', str(a.rank), '--max-length', str(a.max_length), '--accumulation', '1', '--gpus', str(gpus)]
    if getattr(a, 'parallelism', 'ddp') == 'fsdp':
        if a.qlora or gpus < 2:
            raise ValueError(
                'FSDP requires unquantized LoRA and at least two GPUs')
        cmd += ['--parallelism', 'fsdp']
    if not a.qlora:
        cmd.append('--full-precision')
    cache = compute_root()/'hf-cache'
    cache.mkdir(mode=0o700, exist_ok=True)
    cmd[2:2] = ['--init', '--security-opt=no-new-privileges', '--mount',
                f'type=bind,source={cache.resolve()},target=/hf-cache', '-e', 'HF_HOME=/hf-cache']
    cname = 'pipkin-train-'+uuid.uuid4().hex
    cmd[2:2] = ['--name', cname]
    try:
        subprocess.run(cmd, check=True)
    except KeyboardInterrupt:
        subprocess.run(['docker', 'stop', cname], check=False)
        raise


def main():
    p = argparse.ArgumentParser(prog='pipkin model-lab kube',
                                description='Optional Kubernetes backend. Explicit context and namespace required; local execution is unchanged.')
    p.add_argument('--profile')
    p.add_argument('--context')
    p.add_argument('--namespace')
    p.add_argument('--kubeconfig')
    sub = p.add_subparsers(dest='action', required=True)
    sub.add_parser('contexts')
    sub.add_parser('discover')
    sub.add_parser('doctor')
    sub.add_parser('jobs')
    sub.add_parser('profiles')
    rp = sub.add_parser('remove-profile')
    rp.add_argument('--name', required=True)
    rp.add_argument('--confirm-delete', action='store_true')
    sp = sub.add_parser('save-profile')
    sp.add_argument('--name', required=True)
    sp.add_argument('--cluster-context', required=True)
    sp.add_argument('--cluster-namespace', default='pipkin')
    sp.add_argument('--train-image', required=True)
    sp.add_argument('--vllm-image', required=True)
    sp.add_argument('--default-storage-class')
    sp.add_argument('--kubeconfig-file')
    sp.add_argument('--s3-uri')
    sp.add_argument('--s3-endpoint')
    sp.add_argument('--s3-pod-endpoint')
    sp.add_argument('--s3-secret')
    sp.add_argument('--node-selectors-json')
    sp.add_argument('--tolerations-json')
    sp.add_argument('--image-pull-secret')
    cp = sub.add_parser('container-train')
    cp.add_argument('--demo-dir', required=True)
    cp.add_argument('--output', required=True)
    cp.add_argument('--image', default='pipkin-training:demo')
    cp.add_argument('--model', default=BASE)
    cp.add_argument('--epochs', type=float, default=2)
    cp.add_argument('--rank', type=int, default=4)
    cp.add_argument('--max-length', type=int, default=512)
    cp.add_argument('--qlora', action='store_true')
    cp.add_argument('--confirm-submit', action='store_true')
    t = sub.add_parser('train')
    t.add_argument('--name', type=name, required=True)
    t.add_argument('--image', default=None)
    for field in ('schema', 'data', 'holdout-data', 'demo-dir'):
        t.add_argument('--'+field)
    t.add_argument('--revision', default='main')
    t.add_argument('--model', default=BASE)
    t.add_argument('--rank', type=int, default=4)
    t.add_argument('--epochs', type=float, default=2)
    t.add_argument('--max-length', type=int, default=512)
    t.add_argument('--qlora', action='store_true')
    t.add_argument('--storage', default='20Gi')
    t.add_argument('--storage-class')
    t.add_argument('--deadline', type=int, default=7200)
    t.add_argument('--confirm-submit', action='store_true')
    for action in ('status', 'logs', 'cancel', 'fetch', 'serve', 'forward', 'stop-serving', 'clean-inputs', 'delete-storage', 'clean-rendezvous'):
        s = sub.add_parser(action)
        s.add_argument('--name', required=True, type=name)
        if action in ('cancel', 'stop-serving', 'clean-inputs', 'delete-storage', 'clean-rendezvous'):
            s.add_argument('--confirm-delete', action='store_true')
        if action == 'fetch':
            s.add_argument('--output', required=True)
            s.add_argument('--image', default=None)
            s.add_argument('--from-s3', action='store_true')
        if action == 'serve':
            s.add_argument('--image', default=None)
            s.add_argument('--run', required=True,
                           help='fetched local run directory')
            s.add_argument('--adapter', default='ticket-demo')
            s.add_argument('--max-model-len', type=int, default=2048)
            s.add_argument('--confirm-submit', action='store_true')
        if action == 'logs':
            s.add_argument('--follow', action='store_true')
        if action == 'forward':
            s.add_argument('--port', type=int, default=8000)
    for parser in (t, sub.choices['serve'], sub.choices['fetch']):
        parser.add_argument('--node-selector', action='append', default=[],
                            help='optional Kubernetes node label KEY=VALUE; repeat as needed')
        parser.add_argument('--tolerations-json',
                            help='optional Kubernetes tolerations JSON array')
        parser.add_argument(
            '--image-pull-secret', help='existing image pull secret in the selected namespace')
    for parser in (t, cp):
        parser.add_argument('--gpus', type=gpu_count, default=1,
                            help='GPUs on one node; >1 uses DDP')
    t.add_argument('--nodes', type=gpu_count, default=1)
    for parser in (t, cp):
        parser.add_argument(
            '--parallelism', choices=['ddp', 'fsdp'], default='ddp')
    a = p.parse_args()
    if a.action == 'contexts':
        cmd = ['kubectl']
        if a.kubeconfig:
            cmd += ['--kubeconfig', a.kubeconfig]
        subprocess.run([*cmd, 'config', 'get-contexts'], check=True)
        return
    if a.action == 'container-train':
        container_train(a)
        return
    if a.action == 'remove-profile':
        if not a.confirm_delete:
            raise ValueError(
                'add --confirm-delete to remove only the local profile')
        profile_path(a.name).unlink()
        return
    if a.action == 'save-profile':
        if a.s3_uri:
            validate_s3(a.s3_uri, a.s3_endpoint, a.s3_secret)
            validate_s3(a.s3_uri, a.s3_pod_endpoint, a.s3_secret)
        elif a.s3_endpoint or a.s3_pod_endpoint or a.s3_secret:
            raise ValueError('configure S3 root with endpoint/secret')
        selectors = json.loads(
            a.node_selectors_json) if a.node_selectors_json else {}
        tolerations = json.loads(
            a.tolerations_json) if a.tolerations_json else []
        if not isinstance(selectors, dict) or not all(isinstance(k, str) and isinstance(v, str) and k for k, v in selectors.items()):
            raise ValueError(
                'node selectors must be a JSON object of string labels')
        if not isinstance(tolerations, list) or not all(isinstance(v, dict) for v in tolerations):
            raise ValueError('tolerations must be a JSON array of objects')
        path = profile_path(a.name)
        if path.exists():
            raise ValueError('profile exists; choose a new version')
        write_record(path, dict(name=a.name, context=a.cluster_context, namespace=a.cluster_namespace, train_image=a.train_image, vllm_image=a.vllm_image, storage_class=a.default_storage_class, kubeconfig=a.kubeconfig_file,
                     s3_uri=a.s3_uri, s3_endpoint=a.s3_endpoint, s3_pod_endpoint=a.s3_pod_endpoint, s3_secret=a.s3_secret, node_selectors=selectors, tolerations=tolerations, image_pull_secret=a.image_pull_secret), exclusive=True)
        print(path)
        return
    if a.action in ('profiles', 'jobs'):
        pattern = 'profile-*.json' if a.action == 'profiles' else 'job-*.json'
        print(json.dumps([json.loads(x.read_text())
              for x in sorted(compute_root().glob(pattern))], indent=2))
        return
    profile = json.loads(profile_path(
        a.profile).read_text()) if a.profile else {}
    if profile:
        for field in ('context', 'namespace', 'kubeconfig'):
            explicit = getattr(a, field, None)
            if explicit and explicit != profile.get(field):
                raise ValueError('cannot override '+field +
                                 ' on a saved profile; create a separate profile')
    a.kubeconfig = a.kubeconfig or profile.get('kubeconfig')
    a.context = a.context or profile.get(
        'context') or os.getenv('PIPKIN_KUBE_CONTEXT')
    a.namespace = a.namespace or profile.get(
        'namespace') or os.getenv('PIPKIN_KUBE_NAMESPACE')
    if a.action in ('train', 'fetch', 'serve'):
        a.node_selector = a.node_selector or [
            k+'='+v for k, v in profile.get('node_selectors', {}).items()]
        a.tolerations_json = a.tolerations_json or json.dumps(
            profile.get('tolerations', []))
        a.image_pull_secret = a.image_pull_secret or profile.get(
            'image_pull_secret')
        key = 'vllm_image' if a.action == 'serve' else 'train_image'
        a.image = a.image or profile.get(key) or os.getenv(
            'PIPKIN_KUBE_VLLM_IMAGE' if a.action == 'serve' else 'PIPKIN_KUBE_TRAIN_IMAGE')
    if a.action == 'train':
        a.storage_class = a.storage_class or profile.get('storage_class')
        a.s3_uri = profile.get('s3_uri')
        a.s3_endpoint = profile.get('s3_endpoint')
        a.s3_pod_endpoint = profile.get('s3_pod_endpoint')
        a.s3_secret = profile.get('s3_secret')
    if not a.context or not a.namespace:
        p.error(
            'specify --context and --namespace or export PIPKIN_KUBE_CONTEXT and PIPKIN_KUBE_NAMESPACE')
    if a.action == 'fetch' and a.from_s3:
        fetch_s3(a)
        return
    if a.action in ('train', 'fetch', 'serve') and not a.image:
        p.error('specify --image or the matching PIPKIN_KUBE_*_IMAGE variable')
    if a.action == 'doctor':
        diagnostics(a)
        return
    if a.action == 'discover':
        kubectl(a, 'get', 'jobs,pvc,deploy,svc', '-l',
                'app.kubernetes.io/managed-by=pipkin-model-lab')
        for query in [('nodes', '-o', 'custom-columns=NAME:.metadata.name,GPU:.status.allocatable.nvidia\\.com/gpu'), ('storageclass',)]:
            try:
                kubectl(a, 'get', *query)
            except subprocess.CalledProcessError:
                print(
                    f'Cannot inspect {query[0]}; ask your cluster administrator to confirm availability.', file=sys.stderr)
        return
    n = a.name
    if a.action == 'train':
        items = training(a)
        if not a.confirm_submit:
            print(f'Plan: {a.context}/{a.namespace}: create PVC ({a.storage}) and {a.nodes}-node Job ({a.gpus} GPUs/node, {a.parallelism}) {n}. Inputs via '+(
                a.s3_uri if a.s3_uri else 'namespace Secret')+'. Add --confirm-submit to proceed.')
            return
        if job_path(a).exists():
            raise FileExistsError(
                'job name already has a local record; choose a fresh name')
        record_job(a, 'submitting', exclusive=True, run_id=uuid.uuid4(
        ).hex, gpus=a.gpus*a.nodes, nodes=a.nodes, parallelism=a.parallelism)
        try:
            if a.s3_uri:
                stage_s3(a)
            create(a, items)
        except Exception:
            record_job(
                a, 'submission failed; inspect cluster for partial resources')
            raise
        record_job(a, 'submitted')
        return
    if a.action == 'serve':
        if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,79}', a.adapter) or a.max_model_len < 32:
            raise ValueError('invalid adapter name or model length')
        if not a.confirm_submit:
            print(
                f'Plan: deploy internal vLLM service {n}-serve using one GPU and the existing run PVC. Add --confirm-submit.')
            return
        owned(a, 'pvc', n)
        j = owned(a, 'job', n)
        if not job_succeeded(j):
            raise ValueError('training must succeed before serving')
        manifest = json.loads((Path(a.run)/'manifest.json').read_text())
        if manifest.get('status') != 'complete' or not manifest.get('revision'):
            raise ValueError('completed fetched manifest required')
        # Bind serving to the model requested by the Job and resolved revision from its fetched run.
        cmd = j['spec']['template']['spec']['containers'][0]['command']
        if '--' in cmd:
            cmd = cmd[cmd.index('--')+1:]
        if manifest.get('base_model') != cmd[cmd.index('--model')+1] or manifest.get('rank') != int(cmd[cmd.index('--rank')+1]):
            raise ValueError('manifest does not match training Job')
        a.model, a.revision, a.rank = manifest['base_model'], manifest['revision'], manifest['rank']
        create(a, serving(a))
        record_job(a, 'succeeded', serving='submitted')
        return
    if a.action == 'status':
        j = owned(a, 'job', n)
        status = j.get('status', {})
        current = json.loads(job_path(a).read_text()
                             ) if job_path(a).exists() else {}
        training_status = 'succeeded' if job_succeeded(j) else 'failed' if any(c.get('type') == 'Failed' and c.get(
            'status') == 'True' for c in status.get('conditions', [])) else 'running or pending'
        record_job(a, training_status)
        kubectl(a, 'describe', 'job', n)
        if current.get('serving') and current['serving'] != 'stopped':
            try:
                d = owned(a, 'deployment', n+'-serve')
                record_job(a, training_status, serving='ready' if d.get(
                    'status', {}).get('readyReplicas', 0) > 0 else 'pending')
            except subprocess.CalledProcessError:
                record_job(a, training_status,
                           serving='unknown — inspect deployment')
    elif a.action == 'logs':
        j = owned(a, 'job', n)
        if j['spec'].get('completionMode') == 'Indexed':
            kubectl(a, 'logs', '-l', 'pipkin-training-run='+n, '--all-containers=true',
                    '--prefix=true', '--tail=-1', *(['-f', '--max-log-requests=64'] if a.follow else []))
        else:
            kubectl(a, 'logs', *(['-f'] if a.follow else []), 'job/'+n)
    elif a.action == 'cancel':
        if not a.confirm_delete:
            raise ValueError(
                'add --confirm-delete; PVC and inputs are retained')
        j = owned(a, 'job', n)
        kubectl(a, 'delete', 'job', n)
        if j['spec'].get('completionMode') == 'Indexed':
            owned(a, 'service', n+'-rdzv')
            kubectl(a, 'delete', 'service', n+'-rdzv')
        record_job(a, 'cancelled')
    elif a.action == 'clean-rendezvous':
        if not a.confirm_delete:
            raise ValueError('add --confirm-delete')
        j = owned(a, 'job', n)
        if not job_terminal(j):
            raise ValueError('job must be terminal')
        owned(a, 'service', n+'-rdzv')
        kubectl(a, 'delete', 'service', n+'-rdzv')
    elif a.action == 'clean-inputs':
        if not a.confirm_delete:
            raise ValueError('add --confirm-delete')
        require_stopped_training(a)
        owned(a, 'secret', n)
        kubectl(a, 'delete', 'secret', n)
    elif a.action == 'delete-storage':
        if not a.confirm_delete:
            raise ValueError(
                'add --confirm-delete to permanently delete remote artifacts')
        require_stopped_training(a)
        # Check actual live consumers, not stale local dashboard records.
        pods = json.loads(
            kubectl(a, 'get', 'pods', '-o', 'json', capture=True))
        for pod in pods.get('items', []):
            if pod.get('status', {}).get('phase') not in ('Succeeded', 'Failed') and any(v.get('persistentVolumeClaim', {}).get('claimName') == n for v in pod.get('spec', {}).get('volumes', [])):
                raise ValueError(
                    'PVC still has a live pod consumer; stop serving or cancel the workload first')
        owned(a, 'pvc', n)
        kubectl(a, 'delete', 'pvc', n, '--wait=false')
    elif a.action == 'forward':
        owned(a, 'service', n+'-serve')
        kubectl(a, 'port-forward', '--address', '127.0.0.1',
                'svc/'+n+'-serve', f'{a.port}:8000')
    elif a.action == 'stop-serving':
        if not a.confirm_delete:
            raise ValueError('add --confirm-delete')
        for kind in ('deployment', 'service'):
            owned(a, kind, n+'-serve')
            kubectl(a, 'delete', kind, n+'-serve')
        current = json.loads(job_path(a).read_text()
                             ) if job_path(a).exists() else {}
        record_job(a, current.get('status', 'unknown'), serving='stopped')
    elif a.action == 'fetch':
        owned(a, 'pvc', n)
        j = owned(a, 'job', n)
        if not job_succeeded(j):
            raise ValueError('training must succeed before fetching')
        output = Path(a.output).resolve()
        if output.exists():
            raise ValueError('choose a fresh output directory')
        reader = n+'-reader'
        c = {'name': 'reader', 'image': a.image, 'command': ['sleep', '1800'], 'volumeMounts': [
            {'name': 'artifacts', 'mountPath': '/artifacts', 'readOnly': True}]}
        create(a, [obj('Pod', 'v1', reader, podspec(c, [pvcvol(n)], options=a))])
        try:
            kubectl(a, 'wait', '--for=condition=Ready',
                    'pod/'+reader, '--timeout=180s')
            output.mkdir(parents=True, mode=0o700)
            kubectl(a, 'cp', reader+':/artifacts/run/.', str(output))
        finally:
            kubectl(a, 'delete', 'pod', reader, '--ignore-not-found=true')
        manifest = json.loads((output/'manifest.json').read_text())
        if manifest.get('status') != 'complete' or not (output/'adapter').is_dir():
            raise ValueError(
                'incomplete fetched run; inspect the output before retrying')
        record_job(a, 'succeeded', local_run=str(output))
        print('Fetched run; use model-lab register to verify and register locally.')


if __name__ == '__main__':
    try:
        main()
    except KeyboardInterrupt:
        print(
            'Client interrupted; check remote job status before retrying.', file=sys.stderr)
        sys.exit(130)
    except (ValueError, OSError, KeyError, subprocess.CalledProcessError) as e:
        print('Model Lab Kubernetes:', e, file=sys.stderr)
        sys.exit(1)
