import importlib.util
import os
from pathlib import Path
import subprocess
import sys
import unittest
import tempfile
from unittest.mock import patch
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT/'cmd/pipkin/model_lab_kube.py'
spec = importlib.util.spec_from_file_location('kube', SCRIPT)
kube = importlib.util.module_from_spec(spec)
spec.loader.exec_module(kube)
DEMO = ROOT/'examples/model-lab/ticket-demo'


class KubernetesTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        env = patch.dict(os.environ, {"PIPKIN_MODEL_LAB_HOME": temp.name})
        env.start()
        self.addCleanup(env.stop)

    def args(self):
        return SimpleNamespace(name='pipkin-test', demo_dir=str(DEMO), schema=None, data=None, holdout_data=None, image='example/train:v1', storage='20Gi', storage_class=None, model=kube.BASE, revision='main', rank=4, epochs=2, max_length=512, qlora=False, deadline=7200)

    def test_training_manifest(self):
        secret, pvc, job = kube.training(self.args())
        self.assertEqual(set(secret['data']), {
                         'schema.json', 'train.jsonl', 'holdout.jsonl'})
        self.assertEqual(pvc['spec']['accessModes'], ['ReadWriteOnce'])
        pod = job['spec']['template']['spec']
        self.assertFalse(pod['automountServiceAccountToken'])
        self.assertTrue(pod['securityContext']['runAsNonRoot'])
        c = pod['containers'][0]
        self.assertEqual(c['resources']['limits']['nvidia.com/gpu'], 1)
        self.assertIn('--full-precision', c['command'])
        self.assertEqual(job['spec']['backoffLimit'], 0)

    def test_plan_never_calls_kubectl(self):
        with patch.object(sys, 'argv', ['kube', '--context', 'test', '--namespace', 'pipkin', 'train', '--name', 'test', '--image', 'example/train:v1', '--demo-dir', str(DEMO)]), patch.object(kube, 'kubectl') as k:
            kube.main()
            k.assert_not_called()

    def test_confirmed_submission(self):
        args = ['kube', '--context', 'test', '--namespace', 'pipkin', 'train', '--name',
                'test', '--image', 'example/train:v1', '--demo-dir', str(DEMO), '--confirm-submit']
        with patch.object(sys, 'argv', args), patch.object(kube, 'kubectl') as k:
            kube.main()
            self.assertEqual(k.call_count, 3)
            self.assertEqual([c.kwargs['data']['kind'] for c in k.call_args_list], [
                             'Secret', 'PersistentVolumeClaim', 'Job'])
            self.assertTrue(all(
                c.args[0].context == 'test' and c.args[0].namespace == 'pipkin' for c in k.call_args_list))

    def test_scheduling_options(self):
        a = self.args()
        a.node_selector = ['gpu=true']
        a.tolerations_json = '[{"key":"gpu","operator":"Exists"}]'
        a.image_pull_secret = 'registry-secret'
        pod = kube.training(a)[2]['spec']['template']['spec']
        self.assertEqual(pod['nodeSelector'], {'gpu': 'true'})
        self.assertEqual(pod['imagePullSecrets'], [
                         {'name': 'registry-secret'}])
        self.assertEqual(pod['tolerations'][0]['key'], 'gpu')

    def test_serving_is_internal(self):
        a = self.args()
        a.adapter = 'test'
        a.max_model_len = 2048
        deploy, svc = kube.serving(a)
        self.assertEqual(svc['spec']['type'], 'ClusterIP')
        self.assertEqual(deploy['spec']['selector']
                         ['matchLabels'], svc['spec']['selector'])
        self.assertIn('test=/artifacts/run/adapter',
                      deploy['spec']['template']['spec']['containers'][0]['command'])

    def test_cancel_requires_consent(self):
        with patch.object(sys, 'argv', ['kube', '--context', 'test', '--namespace', 'pipkin', 'cancel', '--name', 'test']), patch.object(kube, 'kubectl') as k:
            with self.assertRaises(ValueError):
                kube.main()
            k.assert_not_called()

    def test_unowned_resource(self):
        with patch.object(kube, 'kubectl', return_value='{"metadata":{"labels":{}}}'):
            with self.assertRaises(ValueError):
                kube.owned(None, 'job', 'pipkin-test')


if __name__ == '__main__':
    unittest.main()
