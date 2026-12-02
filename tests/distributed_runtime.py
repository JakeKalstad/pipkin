"""Optional real two-process CPU collective; no GPU or model download."""
import subprocess
import sys

worker = '''import os, sys, torch
from datetime import timedelta
torch.distributed.init_process_group('gloo', timeout=timedelta(seconds=30))
t = torch.tensor([int(os.environ['RANK']) + 1])
torch.distributed.all_reduce(t)
assert t.item() == 3
assert sys.argv[1:] == ['train', '--gpus', '2']
print('DDP launcher rank', os.environ['RANK'], 'PASS', flush=True)
torch.distributed.destroy_process_group()
'''
subprocess.run([sys.executable, '-I', '-m', 'torch.distributed.run', '--standalone', '--nnodes=1',
                '--nproc-per-node=2', '--max-restarts=0', '--no-python', sys.executable, '-I', '-u', '-c', worker,
                'train', '--gpus', '2'], check=True, timeout=90)
