import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from types import SimpleNamespace
import io

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location(
    'lab', ROOT/'cmd/pipkin/model_lab.py')
lab = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lab)


class ModelLabTest(unittest.TestCase):
    def setUp(self):
        self.check = lab.validator(ROOT/'examples/model-lab/schema.json')
        self.rows = lab.records(
            ROOT/'examples/model-lab/examples.jsonl', self.check)

    def test_split(self):
        a, b = lab.split(self.rows, 42, .2)
        self.assertEqual((a, b), lab.split(self.rows, 42, .2))
        self.assertFalse({r['prompt'] for r in a} & {r['prompt'] for r in b})
        self.assertEqual(len(a)+len(b), len(self.rows))

    def test_bad_data(self):
        with tempfile.TemporaryDirectory() as d:
            path = Path(d)/'bad.jsonl'
            for row in ['{"prompt":"a","output":{"category":"bogus","urgent":false}}', '{"prompt":"a","output":null}', '{"prompt":"a","prompt":"b","output":null}']:
                path.write_text(row)
                with self.assertRaises(ValueError):
                    lab.records(path, self.check)
            lab.write_rows(path, [self.rows[0], self.rows[0]])
            with self.assertRaises(ValueError):
                lab.records(path, self.check)

    def test_evaluation(self):
        row = self.rows[0]
        args = SimpleNamespace(model='local', base_url='http://localhost/v1',
                               mode='json_schema', max_tokens=100, api_key_env=None, timeout=1, report=None)

        def respond(req, timeout):
            body = json.loads(req.data)
            self.assertEqual(body['response_format']
                             ['json_schema']['schema'], self.check.schema)
            return io.BytesIO(json.dumps({'choices': [{'finish_reason': 'stop', 'message': {'content': json.dumps(row['output'])}}]}).encode())
        with patch.object(lab.urllib.request, 'urlopen', side_effect=respond):
            self.assertEqual(lab.evaluate(args, self.check, [row]), 0)
        with patch.object(lab.urllib.request, 'urlopen', side_effect=OSError('offline')):
            self.assertEqual(lab.evaluate(args, self.check, [row]), 1)


class ModelLabLifecycleTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.env = patch.dict(
            lab.os.environ, {'PIPKIN_MODEL_LAB_HOME': str(self.root/'registry')})
        self.env.start()
        self.addCleanup(self.env.stop)
        self.schema = ROOT/'examples/model-lab/schema.json'
        self.check = lab.validator(self.schema)
        self.rows = lab.records(
            ROOT/'examples/model-lab/examples.jsonl', self.check)

    def command(self, *args):
        with patch.object(lab.sys, 'argv', ['lab', *map(str, args)]):
            return lab.main()

    def test_inline_contract_and_model_ids(self):
        raw = '{"type":"object"}'
        self.assertEqual(self.command('contract-inline',
                         '--name', 'inline-v1', '--schema-json', raw), 0)
        path = self.root/'registry'/'contracts'/'inline-v1'
        self.assertEqual(json.loads(path.read_text()), json.loads(raw))
        with self.assertRaises(FileExistsError):
            self.command('contract-inline', '--name',
                         'inline-v1', '--schema-json', raw)
        with self.assertRaises(ValueError):
            self.command('contract-inline', '--name',
                         '../invalid', '--schema-json', raw)
        with self.assertRaises(ValueError):
            self.command('model-ids')
        with patch.object(lab.urllib.request, 'urlopen', return_value=io.BytesIO(b'{"data":[{"id":"local-1"}]}')) as mock:
            self.assertEqual(self.command('model-ids', '--confirm-send'), 0)
            self.assertEqual(
                mock.call_args.args[0].full_url, 'http://127.0.0.1:8000/v1/models')

    def test_text_contracts(self):
        check = lab.validator(
            ROOT/'examples/model-lab/text-choice.schema.json')
        check.validate('PASS')
        with self.assertRaises(Exception):
            check.validate('"PASS"')
        body = {}
        lab.constrain(body, check.schema, 'structured')
        self.assertEqual(body['structured_outputs'], {
                         'choice': ['PASS', 'FAIL', 'REVIEW']})
        grammar = lab.validator(
            ROOT/'examples/model-lab/text-grammar.schema.json')
        grammar.validate('STATUS:OK')
        with self.assertRaises(Exception):
            grammar.validate('STATUS:MAYBE')
        body = {}
        lab.constrain(body, grammar.schema, 'structured')
        self.assertTrue(body['structured_outputs']
                        ['grammar'].startswith('root ::='))

    def test_teacher_review_dataset_and_merge(self):
        prompts = self.root/'prompts.jsonl'
        prompts.write_text(json.dumps({'prompt': self.rows[0]['prompt']})+'\n')
        candidate = self.root/'candidate.jsonl'
        approved = self.root/'approved.jsonl'
        decisions = self.root/'decisions.json'

        def response(req, timeout):
            payload = json.loads(req.data)
            self.assertEqual(payload['model'], 'teacher')
            return io.BytesIO(json.dumps({'choices': [{'finish_reason': 'stop', 'message': {'content': json.dumps(self.rows[0]['output'])}}]}).encode())
        args = ['generate', '--schema', self.schema, '--prompts', prompts, '--output',
                candidate, '--model', 'teacher', '--base-url', 'http://localhost/v1']
        with self.assertRaises(ValueError):
            self.command(*args)
        with patch.object(lab.urllib.request, 'urlopen', side_effect=response):
            self.assertEqual(self.command(*args, '--confirm-send'), 0)
        self.assertEqual(self.command('review-plan', '--schema',
                         self.schema, '--data', candidate, '--output', decisions), 0)
        with self.assertRaises(ValueError):
            self.command('review', '--schema', self.schema, '--data',
                         candidate, '--decisions', decisions, '--output', approved)
        d = json.loads(decisions.read_text())
        d['decisions']['1'] = 'approve'
        decisions.write_text(json.dumps(d))
        self.assertEqual(self.command('review', '--schema', self.schema, '--data',
                         candidate, '--decisions', decisions, '--output', approved), 0)
        self.assertEqual(self.command('dataset', '--name', 'approved-v1',
                         '--schema', self.schema, '--data', approved, '--reviewed'), 0)
        exported = self.root/'exported'
        self.assertEqual(self.command('dataset-export', '--name',
                         'approved-v1', '--output', exported), 0)
        self.assertEqual(lab.records(exported/'examples.jsonl',
                         self.check), lab.records(approved, self.check))
        merged = self.root/'merged.jsonl'
        self.assertEqual(self.command('merge', '--schema', self.schema,
                         '--data', approved, '--data', candidate, '--output', merged), 0)
        self.assertEqual(len(lab.records(merged, self.check)), 1)

    def test_synthesize(self):
        out = self.root/'synthetic.jsonl'
        task = self.root/'task.txt'
        task.write_text('Classify tickets')
        def response(req, timeout): return io.BytesIO(json.dumps({'choices': [
            {'finish_reason': 'stop', 'message': {'content': json.dumps(self.rows[:2])}}]}).encode())
        with patch.object(lab.urllib.request, 'urlopen', side_effect=response):
            self.assertEqual(self.command('synthesize', '--schema', self.schema, '--task-file', task, '--output',
                             out, '--model', 'teacher', '--base-url', 'http://localhost/v1', '--count', '2', '--confirm-send'), 0)
        self.assertEqual(len(lab.records(out, self.check)), 2)

    def test_benchmark_promote_and_infer(self):
        run = self.root/'run'
        (run/'adapter').mkdir(parents=True)
        (run/'adapter'/'adapter_config.json').write_text('{}')
        (run/'adapter'/'adapter_model.safetensors').write_bytes(b'mock fixture, not real weights')
        lab.write_json(run/'schema.json', self.check.schema)
        lab.write_rows(run/'holdout.jsonl', self.rows)
        lab.write_json(run/'manifest.json', {'base_model': 'base', 'revision': 'test', 'rank': 8, 'max_length': 1024, 'status': 'complete',
                       'contract_sha256': lab.canonical_digest(self.check.schema), 'holdout_sha256': lab.digest(run/'holdout.jsonl')})
        self.assertEqual(self.command('register', '--name',
                         'adapter-v1', '--run', run), 0)
        outputs = {r['prompt']: r['output'] for r in self.rows}

        def response(req, timeout):
            body = json.loads(req.data)
            prompt = body['messages'][-1]['content']
            value = outputs[prompt]
            content = json.dumps(
                value) if body['model'] == 'adapter-v1' else 'not JSON'
            return io.BytesIO(json.dumps({'choices': [{'finish_reason': 'stop', 'message': {'content': content}}]}).encode())
        with patch.object(lab.urllib.request, 'urlopen', side_effect=response):
            self.assertEqual(self.command('benchmark-promote', '--name', 'adapter-v1',
                             '--output', self.root/'reports', '--min-examples', '2'), 0)
            prompt = self.root/'prompt.txt'
            prompt.write_text(self.rows[0]['prompt'])
            self.assertEqual(self.command(
                'infer', '--schema', self.schema, '--prompt-file', prompt, '--confirm-send'), 0)
        active = lab.named('active', lab.canonical_digest(self.check.schema))
        self.assertEqual(json.loads(active.read_text())['model'], 'adapter-v1')
        # Failed evaluation leaves previous active selection untouched.
        report = self.root/'reports'/'candidate.json'
        bad = json.loads(report.read_text())
        bad['summary']['exact_match'] = 0
        report.write_text(json.dumps(bad))
        with self.assertRaises(ValueError):
            self.command('promote', '--name', 'adapter-v1', '--baseline', self.root /
                         'reports'/'baseline.json', '--candidate', report, '--min-examples', '2')
        (run/'adapter'/'adapter_model.safetensors').write_bytes(b'tampered')
        with self.assertRaises(ValueError):
            lab.registered('adapter-v1')
