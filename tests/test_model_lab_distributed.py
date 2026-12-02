"""Offline coverage for DDP launch, failure and remote GPU allocation."""
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]


def load(name):
    spec = importlib.util.spec_from_file_location(
        name, ROOT/'cmd/pipkin'/f'{name}.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


lab = load('model_lab')
kube = load('model_lab_kube')
DEMO = ROOT/'examples/model-lab/ticket-demo'


class DistributedTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        env = patch.dict(
            os.environ, {'PIPKIN_MODEL_LAB_HOME': str(self.root/'registry')})
        env.start()
        self.addCleanup(env.stop)
        self.target = self.root/'run'
        self.args = ['train', '--schema', str(DEMO/'schema.json'), '--data', str(DEMO/'train.jsonl'), '--holdout-data', str(
            DEMO/'holdout.jsonl'), '--model', 'base', '--output', str(self.target), '--gpus', '2']

    def fake_torch(self, count=2):
        return SimpleNamespace(cuda=SimpleNamespace(device_count=lambda: count), distributed=SimpleNamespace(is_nccl_available=lambda: True))

    def test_launch_and_commit_only_after_success(self):
        def fake_launch(command, **kwargs):
            self.assertIn('--nproc-per-node=2', command)
            self.assertIn('--standalone', command)
            self.assertIn('--max-restarts=0', command)
            self.assertEqual(kwargs['env']['PIPKIN_DDP_WORKER'], '1')
            self.assertEqual(json.loads(
                (self.target/'manifest.json').read_text())['status'], 'training')
            lab.write_json(self.target/'manifest.json',
                           {'status': 'finalizing', 'world_size': 2})
            (self.target/'adapter').mkdir()
            for name in ('adapter_config.json', 'adapter_model.safetensors'):
                (self.target/'adapter'/name).write_text('mock artifact')
            process = Mock()
            process.wait.return_value = 0
            return process
        with patch.object(sys, 'argv', ['lab', *self.args]), patch.dict(sys.modules, {'torch': self.fake_torch()}), patch.object(lab.subprocess, 'Popen', side_effect=fake_launch):
            self.assertEqual(lab.main(), 0)
        self.assertEqual(json.loads(
            (self.target/'manifest.json').read_text())['status'], 'complete')

    def test_failed_worker_does_not_commit(self):
        process = Mock()
        process.wait.return_value = 1
        with patch.object(sys, 'argv', ['lab', *self.args]), patch.dict(sys.modules, {'torch': self.fake_torch()}), patch.object(lab.subprocess, 'Popen', return_value=process):
            with self.assertRaises(RuntimeError):
                lab.main()
        self.assertEqual(json.loads(
            (self.target/'manifest.json').read_text())['status'], 'failed')

    def test_insufficient_gpus(self):
        with patch.object(sys, 'argv', ['lab', *self.args]), patch.dict(sys.modules, {'torch': self.fake_torch(1)}), patch.object(lab.subprocess, 'Popen') as launch:
            with self.assertRaisesRegex(ValueError, 'only 1 visible'):
                lab.main()
            launch.assert_not_called()
        self.assertEqual(json.loads(
            (self.target/'manifest.json').read_text())['status'], 'failed')

    def test_existing_run_not_overwritten(self):
        self.target.mkdir()
        lab.write_json(self.target/'manifest.json', {'status': 'complete'})
        with patch.object(sys, 'argv', ['lab', *self.args]):
            with self.assertRaises(FileExistsError):
                lab.main()
        self.assertEqual(json.loads(
            (self.target/'manifest.json').read_text())['status'], 'complete')

    def test_kube_multi_gpu_manifest(self):
        a = SimpleNamespace(name='pipkin-test', demo_dir=str(DEMO), schema=None, data=None, holdout_data=None, image='train:v1', storage='20Gi',
                            storage_class=None, model=kube.BASE, revision='main', rank=4, epochs=2, max_length=512, qlora=False, deadline=7200, gpus=4)
        _, _, job = kube.training(a)
        pod = job['spec']['template']['spec']
        container = pod['containers'][0]
        self.assertEqual(container['resources']['limits']['nvidia.com/gpu'], 4)
        self.assertEqual(
            container['command'][container['command'].index('--gpus')+1], '4')
        self.assertIn({'name': 'shm', 'mountPath': '/dev/shm'},
                      container['volumeMounts'])
        self.assertEqual(job['spec']['backoffLimit'], 0)

    def test_docker_multi_gpu_manifest(self):
        a = SimpleNamespace(demo_dir=str(DEMO), output=str(self.target), image='train:v1',
                            model=kube.BASE, epochs=2, rank=4, max_length=512, qlora=False, confirm_submit=True, gpus=2)
        with patch.object(kube.subprocess, 'run') as run:
            kube.container_train(a)
        cmd = run.call_args.args[0]
        self.assertEqual(cmd.count('--gpus'), 2)
        self.assertEqual(cmd[cmd.index('--gpus')+1], '2')
        self.assertEqual(cmd[len(cmd)-2:], ['2', '--full-precision'])

    def test_gpu_count_limits(self):
        for fn in (lab.gpu_count, kube.gpu_count):
            for n in (0, -1, 65):
                with self.assertRaises(Exception):
                    fn(n)

    def test_multi_node_manifest_and_fsdp(self):
        a = SimpleNamespace(name='pipkin-test', demo_dir=str(DEMO), schema=None, data=None, holdout_data=None, image='train:v1', storage='20Gi', storage_class='shared-rwx',
                            model=kube.BASE, revision='main', rank=4, epochs=2, max_length=512, qlora=False, deadline=7200, gpus=2, nodes=3, parallelism='fsdp')
        secret, pvc, service, job = kube.training(a)
        self.assertEqual(pvc['spec']['accessModes'], ['ReadWriteMany'])
        self.assertEqual(service['spec']['clusterIP'], 'None')
        self.assertTrue(service['spec']['publishNotReadyAddresses'])
        self.assertEqual(job['spec']['completionMode'], 'Indexed')
        self.assertEqual(job['spec']['completions'], 3)
        self.assertEqual(job['spec']['parallelism'], 3)
        pod = job['spec']['template']['spec']
        c = pod['containers'][0]
        self.assertEqual(c['resources']['limits']['nvidia.com/gpu'], 2)
        self.assertEqual(
            c['command'][c['command'].index('--parallelism')+1], 'fsdp')
        self.assertIn('pipkin-test-0.pipkin-test-rdzv', c['command'])
        self.assertIn('affinity', pod)
        self.assertEqual(pod['subdomain'], 'pipkin-test-rdzv')
        self.assertTrue(any(x['name'] == 'PIPKIN_NODE_RANK' for x in c['env']))

    def test_multi_node_requires_rwx_and_fsdp_rejects_qlora(self):
        a = SimpleNamespace(name='pipkin-test', demo_dir=str(DEMO), schema=None, data=None, holdout_data=None, image='train:v1', storage='20Gi', storage_class=None,
                            model=kube.BASE, revision='main', rank=4, epochs=2, max_length=512, qlora=False, deadline=7200, gpus=1, nodes=2, parallelism='ddp')
        with self.assertRaisesRegex(ValueError, 'ReadWriteMany'):
            kube.training(a)
        a.storage_class = 'shared'
        a.parallelism = 'fsdp'
        a.qlora = True
        with self.assertRaisesRegex(ValueError, 'unquantized'):
            kube.training(a)

    def test_topology_validation(self):
        a = SimpleNamespace(nodes=2, gpus=1, node_rank=1, master_addr='node0',
                            master_port=29500, run_id='run-1', parallelism='fsdp', full_precision=True)
        lab.validate_topology(a)
        a.full_precision = False
        with self.assertRaisesRegex(ValueError, 'full-precision'):
            lab.validate_topology(a)
        a.full_precision = True
        a.run_id = None
        with self.assertRaisesRegex(ValueError, 'run-id'):
            lab.validate_topology(a)

    def test_partial_job_cannot_be_served(self):
        self.assertFalse(kube.job_succeeded({'status': {'succeeded': 1}}))
        self.assertTrue(kube.job_succeeded(
            {'status': {'conditions': [{'type': 'Complete', 'status': 'True'}]}}))

    def test_multi_node_launch_uses_static_rendezvous(self):
        args = SimpleNamespace(gpus=1, nodes=2, node_rank=0, master_addr='node0',
                               master_port=29500, run_id='demo', output=str(self.target))
        self.target.mkdir()
        lab.write_json(self.target/'manifest.json',
                       {'status': 'finalizing', 'world_size': 2, 'run_id': 'demo'})
        lab.write_json(self.target/'.node-1.json',
                       {'run_id': 'demo', 'status': 'exited'})
        (self.target/'adapter').mkdir()
        for n in ('adapter_config.json', 'adapter_model.safetensors'):
            (self.target/'adapter'/n).write_text('test')
        proc = Mock()
        proc.wait.return_value = 0
        with patch.dict(sys.modules, {'torch': self.fake_torch()}), patch.object(lab.subprocess, 'Popen', return_value=proc) as start:
            lab.launch_distributed(args)
        command = start.call_args.args[0]
        self.assertIn('--nnodes=2', command)
        self.assertIn('--node-rank=0', command)
        self.assertIn('--master-addr=node0', command)
        self.assertNotIn('--standalone', command)
        self.assertEqual(json.loads(
            (self.target/'manifest.json').read_text())['status'], 'complete')


if __name__ == '__main__':
    unittest.main()
