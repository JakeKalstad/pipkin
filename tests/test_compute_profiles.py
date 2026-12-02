import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import sys

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location(
    'compute', ROOT/'cmd/pipkin/model_lab_kube.py')
k = importlib.util.module_from_spec(spec)
spec.loader.exec_module(k)
DEMO = ROOT/'examples/model-lab/ticket-demo'


class ComputeProfiles(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.env = patch.dict(
            os.environ, {'PIPKIN_MODEL_LAB_HOME': self.tmp.name})
        self.env.start()
        self.addCleanup(self.env.stop)

    def invoke(self, *args):
        with patch.object(sys, 'argv', ['kube', *args]):
            k.main()

    def profile(self, *extra):
        self.invoke('save-profile', '--name', 'demo', '--cluster-context', 'gpu-context',
                    '--cluster-namespace', 'demo-ns', '--train-image', 'train:v1', '--vllm-image', 'vllm:v1', *extra)

    def test_saved_profile_no_network(self):
        with patch.object(k, 'kubectl') as remote:
            self.profile()
            self.invoke('profiles')
            self.invoke('--profile', 'demo', 'train', '--name',
                        'example', '--demo-dir', str(DEMO))
            remote.assert_not_called()
        self.assertEqual(json.loads(k.profile_path('demo').read_text())[
                         'context'], 'gpu-context')

    def test_profile_submission_and_duplicate(self):
        self.profile()
        with patch.object(k, 'kubectl') as remote:
            args = ('--profile', 'demo', 'train', '--name', 'example',
                    '--demo-dir', str(DEMO), '--confirm-submit')
            self.invoke(*args)
            self.assertEqual(remote.call_count, 3)
            with self.assertRaises(FileExistsError):
                self.invoke(*args)
            self.assertEqual(remote.call_count, 3)
        record = json.loads(
            next(k.compute_root().glob('job-*.json')).read_text())
        self.assertEqual(record['status'], 'submitted')
        self.assertEqual(record['namespace'], 'demo-ns')

    def test_remote_identity_bound_to_submission(self):
        from types import SimpleNamespace
        self.profile()
        with patch.object(k, 'kubectl') as remote:
            self.invoke('--profile', 'demo', 'train', '--name',
                        'example', '--demo-dir', str(DEMO), '--confirm-submit')
            record = json.loads(
                next(k.compute_root().glob('job-*.json')).read_text())
            for call in remote.call_args_list:
                self.assertEqual(
                    call.kwargs['data']['metadata']['annotations']['pipkin.dev/run-id'], record['run_id'])
        a = SimpleNamespace(context='gpu-context',
                            namespace='demo-ns', name='pipkin-example')
        replacement = {'metadata': {'labels': k.LABEL,
                                    'annotations': {'pipkin.dev/run-id': 'different'}}}
        with patch.object(k, 'kubectl', return_value=json.dumps(replacement)):
            with self.assertRaisesRegex(ValueError, 'identity differs'):
                k.owned(a, 'job', a.name)
        replacement['metadata']['annotations']['pipkin.dev/run-id'] = record['run_id']
        with patch.object(k, 'kubectl', return_value=json.dumps(replacement)):
            self.assertEqual(k.owned(a, 'job', a.name), replacement)

    def test_s3_plan_and_upload(self):
        self.profile('--s3-uri', 's3://demo-bucket/runs', '--s3-endpoint', 'http://localhost:9000',
                     '--s3-pod-endpoint', 'http://minio:9000', '--s3-secret', 's3-credentials')
        args = ('--profile', 'demo', 'train', '--name',
                'example', '--demo-dir', str(DEMO))
        with patch.object(k, 'kubectl') as remote, patch.object(k, 'aws_copy') as aws:
            self.invoke(*args)
            remote.assert_not_called()
            aws.assert_not_called()
            self.invoke(*args, '--confirm-submit')
            self.assertEqual(aws.call_count, 3)
            self.assertEqual(remote.call_count, 2)
            job = remote.call_args_list[1].kwargs['data']
            c = job['spec']['template']['spec']['containers'][0]
            self.assertEqual(
                c['envFrom'], [{'secretRef': {'name': 's3-credentials'}}])
            self.assertIn('http://minio:9000', c['command'])

    def test_s3_fetch_checksums_and_path(self):
        self.profile('--s3-uri', 's3://demo-bucket/runs',
                     '--s3-secret', 's3-credentials')
        with patch.object(k, 'kubectl'), patch.object(k, 'aws_copy'):
            self.invoke('--profile', 'demo', 'train', '--name',
                        'example', '--demo-dir', str(DEMO), '--confirm-submit')
        content = {'manifest.json': b'{"status":"complete"}', 'schema.json': b'{}',
                   'train.jsonl': b'{}', 'holdout.jsonl': b'{}', 'adapter/config.json': b'{}'}
        inventory = {f: k.hashlib.sha256(b).hexdigest()
                     for f, b in content.items()}

        def copy(endpoint, src, dst):
            if src.endswith('/inventory.json'):
                Path(dst).write_text(json.dumps(inventory))
            else:
                Path(dst).write_bytes(content[src.split('/run/', 1)[1]])
        target = Path(self.tmp.name)/'downloaded'
        with patch.object(k, 'aws_copy', side_effect=copy), patch.object(k, 'kubectl') as remote:
            self.invoke('--profile', 'demo', 'fetch', '--name',
                        'example', '--output', str(target), '--from-s3')
            remote.assert_not_called()
            inventory['../bad'] = '0'*64
            with self.assertRaises(ValueError):
                self.invoke('--profile', 'demo', 'fetch', '--name',
                            'example', '--output', str(target)+'2', '--from-s3')
        self.assertTrue((target/'adapter/config.json').exists())
        self.assertFalse(Path(str(target)+'2').exists())

    def test_local_container_plan_no_docker(self):
        with patch.object(k.subprocess, 'run') as proc:
            self.invoke('container-train', '--demo-dir', str(DEMO),
                        '--output', str(Path(self.tmp.name)/'run'))
            proc.assert_not_called()

    def test_profile_removal_explicit(self):
        self.profile()
        with self.assertRaises(ValueError):
            self.invoke('remove-profile', '--name', 'demo')
        self.invoke('remove-profile', '--name', 'demo', '--confirm-delete')
        self.assertFalse(k.profile_path('demo').exists())

    def test_profile_cannot_change_cluster_coordinates(self):
        self.profile()
        with patch.object(k, 'kubectl') as remote:
            with self.assertRaisesRegex(ValueError, 'cannot override context'):
                self.invoke('--profile', 'demo',
                            '--context', 'other', 'doctor')
            remote.assert_not_called()

    def test_cleanup_blocks_active_training(self):
        self.profile()
        running = {'metadata': {'labels': k.LABEL}, 'status': {'active': 1}}
        with patch.object(k, 'kubectl', return_value=json.dumps(running)) as remote:
            with self.assertRaisesRegex(ValueError, 'training is still active'):
                self.invoke('--profile', 'demo', 'clean-inputs',
                            '--name', 'example', '--confirm-delete')
            self.assertEqual(remote.call_count, 1)

    def test_storage_cleanup_blocks_live_consumer(self):
        self.profile()
        terminal = {'metadata': {'labels': k.LABEL}, 'status': {
            'conditions': [{'type': 'Complete', 'status': 'True'}]}}
        pods = {'items': [{'status': {'phase': 'Pending'}, 'spec': {
            'volumes': [{'persistentVolumeClaim': {'claimName': 'pipkin-example'}}]}}]}
        with patch.object(k, 'kubectl', side_effect=[json.dumps(terminal), json.dumps(pods)]) as remote:
            with self.assertRaisesRegex(ValueError, 'live pod consumer'):
                self.invoke('--profile', 'demo', 'delete-storage',
                            '--name', 'example', '--confirm-delete')
            self.assertEqual(remote.call_count, 2)
