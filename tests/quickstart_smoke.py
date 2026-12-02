"""Offline quickstart: actual CLI and mock HTTP; never trains or calls a real model."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = Path(__file__).resolve().parents[1]
BIN = Path(sys.argv[1]).resolve()
SCHEMA = ROOT / 'examples/model-lab/schema.json'
DATA = ROOT / 'examples/model-lab/examples.jsonl'
ROWS = {r['prompt']: r['output']
        for r in map(json.loads, DATA.read_text().splitlines())}


class Mock(BaseHTTPRequestHandler):
    def reply(self, body):
        b = json.dumps(body).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self):
        if self.path != '/v1/models':
            self.send_error(404)
            return
        self.reply({'data': [{'id': 'quickstart-mock'}]})

    def do_POST(self):
        if self.path != '/v1/chat/completions':
            self.send_error(404)
            return
        b = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        prompt = b['messages'][-1]['content']
        if prompt in ROWS:
            if not ('response_format' in b or 'structured_outputs' in b):
                self.send_error(400)
                return
            result = json.dumps(ROWS[prompt])
        else:
            result = 'OK'
        self.reply({'choices': [{'finish_reason': 'stop', 'message': {
                   'content': result}}], 'usage': {'prompt_tokens': 10, 'completion_tokens': 5}})

    def log_message(self, *args): pass


with tempfile.TemporaryDirectory(prefix='pipkin-quickstart-') as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Mock) as server:
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        root = Path(tmp)
        url = f'http://127.0.0.1:{server.server_port}/v1'
        config = root/'config.json'
        config.write_text(json.dumps(
            {'provider': 'vllm', 'base_url': url, 'model': 'quickstart-mock'}))
        env = {k: v for k, v in os.environ.items() if not (k.startswith(
            ('PIPKIN_', 'LANGFUSE_', 'OPENAI_', 'ANTHROPIC_', 'XAI_')) or k == 'LISTEN_URL')}
        env.update(PIPKIN_CONFIG=str(config), PIPKIN_ENV_FILE=os.devnull, PIPKIN_OUTPUT_DIR=str(
            root/'outputs'), PIPKIN_MODEL_LAB_HOME=str(root/'registry'), PIPKIN_TRAIN_PYTHON=sys.executable)

        def run(*args, stdin=None):
            return subprocess.check_output([str(BIN), *map(str, args)], input=stdin, text=True, env=env, cwd=ROOT, timeout=30)
        assert run('--snippet', stdin='{"user":"Reply OK"}').strip() == 'OK'
        print('PASS: vLLM-compatible snippet (mock)')
        assert 'quickstart-mock' in run('model-lab',
                                        'model-ids', '--base-url', url, '--confirm-send')
        print('PASS: served model discovery (mock)')
        run('model-lab', 'contract', '--name', 'tickets', '--schema', SCHEMA)
        run('model-lab', 'dataset', '--name', 'tickets',
            '--schema', SCHEMA, '--data', DATA, '--reviewed')
        run('model-lab', 'dataset-export', '--name',
            'tickets', '--output', root/'dataset')
        run('model-lab', 'validate', '--schema', root /
            'dataset/schema.json', '--data', root/'dataset/examples.jsonl')
        print('PASS: contract, dataset registry and export')
        report = root/'report.json'
        run('model-lab', 'evaluate', '--model', 'quickstart-mock', '--schema', SCHEMA,
            '--data', DATA, '--base-url', url, '--mode', 'json_schema', '--report', report)
        assert json.loads(report.read_text())['summary']['exact_match'] == 1
        print('PASS: schema-constrained evaluation (fixture outputs, not model quality)')
        prompt = root/'prompt.txt'
        prompt.write_text(next(iter(ROWS)))
        assert json.loads(run('model-lab', 'infer', '--model', 'quickstart-mock', '--schema', SCHEMA, '--prompt-file',
                          prompt, '--base-url', url, '--mode', 'structured', '--confirm-send')) == next(iter(ROWS.values()))
        print('PASS: structured inference (mock)')
    finally:
        server.shutdown()
        thread.join()
