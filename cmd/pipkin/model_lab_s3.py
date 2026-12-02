"""Training-image-only S3 transport. AWS credentials come from the pod environment."""
import argparse
import hashlib
import json
import os
import subprocess
from pathlib import Path
from urllib.parse import urlsplit


def digest(path):
    h = hashlib.sha256()
    with path.open('rb') as f:
        for b in iter(lambda: f.read(1024*1024), b''): h.update(b)
    return h.hexdigest()


def main():
    import boto3
    p = argparse.ArgumentParser()
    p.add_argument('--uri', required=True)
    p.add_argument('--endpoint', default='')
    p.add_argument('--hashes', required=True)
    p.add_argument('command', nargs=argparse.REMAINDER)
    a = p.parse_args()
    u = urlsplit(a.uri)
    bucket = u.netloc
    prefix = u.path.strip('/')
    from botocore.config import Config
    client = boto3.client('s3', endpoint_url=a.endpoint or None, config=Config(
        s3={'addressing_style': 'path'}) if a.endpoint else None)
    hashes = json.loads(a.hashes)
    if set(hashes) != {'schema.json', 'train.jsonl', 'holdout.jsonl'}:
        raise ValueError('invalid input inventory')
    for filename, expected in hashes.items():
        target = Path('/inputs')/filename
        client.download_file(bucket, prefix+'/inputs/'+filename, str(target))
        if digest(target) != expected:
            raise ValueError('input digest mismatch: '+filename)
    command = a.command[1:] if a.command[:1] == ['--'] else a.command
    subprocess.run(command, check=True)
    if int(os.getenv('PIPKIN_NODE_RANK', '0')) != 0:
        return
    run = Path('/artifacts/run')
    if json.loads((run/'manifest.json').read_text()).get('status') != 'complete':
        raise ValueError('training not complete')
    inventory = {}
    for path in sorted(run.rglob('*')):
        if path.is_symlink():
            raise ValueError('symlink in run')
        if not path.is_file():
            continue
        relative = path.relative_to(run).as_posix()
        inventory[relative] = digest(path)
        client.upload_file(str(path), bucket, prefix+'/run/'+relative)
    # Commit marker only after every object is uploaded.
    client.put_object(Bucket=bucket, Key=prefix+'/inventory.json',
                      Body=json.dumps(inventory).encode(), ContentType='application/json')
    print('S3 run committed: '+a.uri, flush=True)


if __name__ == '__main__':
    main()
