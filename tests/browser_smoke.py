#!/usr/bin/env python3
"""Optional real Chromium smoke test. No cloud accounts, GPUs or model calls.
Set PIPKIN_BROWSER_RENDER_ONLY=1 for offline layout checks when browser networking is unavailable.
"""
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request
import urllib.parse

try:
    from playwright.sync_api import sync_playwright
except ImportError:
    sys.exit('Install Playwright first: python3 -m pip install playwright; python3 -m playwright install chromium')

ROOT = Path(__file__).resolve().parents[1]
BIN = Path(sys.argv[1] if len(sys.argv) > 1 else ROOT/'pipkin').resolve()


def main():
    with tempfile.TemporaryDirectory(prefix='pipkin-browser-') as temp:
        base = Path(temp)
        workspace = base/'workspace'
        workspace.mkdir()
        (workspace/'main.go').write_text('package main\n')
        (workspace/'budget.csv').write_text('Item,Amount\nCoffee,5\n')
        (workspace/'.env').write_text('SECRET=not-for-the-picker\n')
        registry = base/'registry'
        compute = registry/'compute'
        compute.mkdir(parents=True)
        profile = {'name': 'browser-test', 'context': 'mock-cluster', 'namespace': 'pipkin',
                   'train_image': 'test/training:v1', 'vllm_image': 'test/vllm:v1'}
        (compute/'profile-browser-test.json').write_text(json.dumps(profile))
        (compute/'job-fixture.json').write_text(json.dumps({'name': 'example', 'profile': 'browser-test', 'context': 'mock-cluster', 'namespace': 'pipkin',
                                                            'status': 'submitted', 'nodes': 2, 'gpus': 4, 'parallelism': 'fsdp', 'updated': '2026-01-01T00:00:00Z', 'local_run': str(base/'retrieved')}))
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            port = sock.getsockname()[1]
        url = f'http://127.0.0.1:{port}'
        env = dict(os.environ, PIPKIN_MODEL_LAB_WEB='1', PIPKIN_WEB_CONTAINER='0', PIPKIN_MODEL_LAB_HOME=str(registry), PIPKIN_OUTPUT_DIR=str(
            base/'outputs'), PIPKIN_ENV_FILE='/dev/null', PIPKIN_CONFIG=str(base/'config.json'), LISTEN_URL=url)
        with (base/'server.log').open('w+') as log:
            server = subprocess.Popen(
                [str(BIN), '--web', str(workspace)], cwd=ROOT, env=env, stdout=log, stderr=log)
            try:
                for _ in range(100):
                    try:
                        with urllib.request.urlopen(url, timeout=1):
                            break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('Web server did not start')
                with sync_playwright() as p:
                    executable = os.getenv('PIPKIN_CHROMIUM') or shutil.which(
                        'chromium') or shutil.which('chromium-browser')
                    launch = {'headless': True, 'args': ['--no-sandbox']}
                    if executable:
                        launch['executable_path'] = executable
                    browser = p.chromium.launch(**launch)
                    page = browser.new_page(
                        viewport={'width': 1440, 'height': 900})
                    render_only = os.getenv(
                        "PIPKIN_BROWSER_RENDER_ONLY") == "1"

                    def navigate(path):
                        if render_only:
                            with urllib.request.urlopen(url+path, timeout=20) as response:
                                status = response.status
                                body = response.read().decode()
                            page.set_content(body, wait_until="load")
                            return status
                        return page.goto(url+path).status
                    errors = []
                    page.on('pageerror', lambda error: errors.append(str(error)))
                    paths = ['/', '/overview', '/models', '/settings', '/experiments', '/project', '/prompt', '/workbook?file=budget.csv', '/instructions', '/profiles',
                             '/help', '/model-lab?group=compute', '/model-lab?group=train', '/model-lab?group=use']
                    for width in (1440, 390):
                        page.set_viewport_size({'width': width, 'height': 900})
                        for path in paths:
                            status = navigate(path)
                            assert status == 200, (path, status)
                            overflow = page.evaluate(
                                'document.documentElement.scrollWidth - window.innerWidth')
                            assert overflow <= 2, (width, path, overflow)
                        print(
                            f'PASS: {len(paths)} routes at {width}px without horizontal page overflow')
                    navigate('/')
                    assert page.locator('input[value="main.go"]').count()
                    assert not page.locator('input[value=".env"]').count()
                    navigate('/model-lab?group=compute')
                    manage = page.get_by_role(
                        'link', name='Manage', exact=True)
                    if render_only:
                        navigate(manage.get_attribute('href'))
                    else:
                        manage.click()
                    selected = page.locator('#compute-status')
                    assert selected.get_attribute('open') is not None
                    assert selected.locator(
                        'select[name=profile]').input_value() == 'browser-test'
                    assert selected.locator(
                        'input[name=name]').input_value() == 'example'
                    page.locator('#compute-serve').locator('summary').click()
                    assert page.locator(
                        '#compute-serve input[name=run]').input_value() == str(base/'retrieved')
                    navigate('/model-lab?group=compute')
                    train = page.locator('#compute-train')
                    train.locator('summary').first.click()
                    train.locator('select[name=profile]').select_option(
                        'browser-test')
                    train.locator(
                        'input[name=demo-dir]').fill(str(ROOT/'examples/model-lab/ticket-demo'))
                    if render_only:
                        # Exercise the actual server with the same form values. Chromium only renders returned HTML.
                        values = train.locator('form').evaluate(
                            "form => Array.from(new FormData(form).entries())")
                        values.append(['action', 'plan'])
                        request = urllib.request.Request(
                            url+'/model-lab', data=urllib.parse.urlencode([tuple(pair) for pair in values]).encode())
                        with urllib.request.urlopen(request, timeout=20) as response:
                            page.set_content(response.read().decode())
                    else:
                        train.get_by_role(
                            'button', name='Preview plan').click()
                    for _ in range(50):
                        if 'Plan:' in page.locator('main').inner_text() and 'completed' in page.locator('main').inner_text():
                            break
                        time.sleep(.1)
                        navigate(
                            "/model-lab?group=compute") if render_only else page.reload()
                    else:
                        raise AssertionError(
                            'preview did not complete: '+page.locator('main').inner_text()[:1000])
                    assert len(list(compute.glob('job-*.json'))
                               ) == 1, 'preview created a job record'
                    assert 'mock-cluster/pipkin' in page.locator(
                        'main').inner_text()
                    print(
                        'PASS: manage job prefills correct profile/run; browser plan preview has no submission side effects')
                    assert not errors, errors
                    screenshot_dir = os.getenv('PIPKIN_BROWSER_SCREENSHOTS')
                    if screenshot_dir:
                        dest = Path(screenshot_dir)
                        dest.mkdir(parents=True, exist_ok=True)
                        for width in (1440, 390):
                            page.set_viewport_size(
                                {'width': width, 'height': 900})
                            for path, name in [('/', 'workspace'), ('/overview', 'overview'), ('/models', 'models'), ('/settings', 'settings'), ('/experiments', 'experiments'), ('/model-lab?group=compute', 'compute')]:
                                navigate(path)
                                page.screenshot(
                                    path=str(dest/f'{name}-{width}.png'))
                    browser.close()
            finally:
                server.terminate()
                try:
                    server.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    server.kill()
                    server.wait()
                if sys.exc_info()[0]:
                    log.seek(0)
                    print(log.read(), file=sys.stderr)


if __name__ == '__main__':
    main()
