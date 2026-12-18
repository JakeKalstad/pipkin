#!/usr/bin/env python3
"""Live ZDR drill; requires Linux Landlock, verified tmpfs and disabled swap."""
import http.server
import json
import os
import pathlib
import re
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


class Inference(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        assert self.path == "/v1/chat/completions", self.path
        data = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        assert "fixture-private-prompt" in data["messages"][-1]["content"]
        body = b'{"choices":[{"message":{"content":"fixture-private-reply"}}]}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


def main():
    binary = str(pathlib.Path(sys.argv[1]).resolve())
    provider = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Inference)
    threading.Thread(target=provider.serve_forever, daemon=True).start()
    try:
        with tempfile.TemporaryDirectory() as disk, tempfile.TemporaryDirectory(dir="/dev/shm") as ram:
            disk = pathlib.Path(disk)
            workspace = disk / "workspace"
            workspace.mkdir()
            (workspace / "fixture.txt").write_text("original")
            home = disk / "home"
            home.mkdir()
            output = disk / "persistent-output"
            output.mkdir()
            (output / "sentinel").write_text("unchanged")
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                port = sock.getsockname()[1]
            web = f"http://127.0.0.1:{port}"
            endpoint = f"http://127.0.0.1:{provider.server_port}/v1"
            env = {
                "PATH": os.environ["PATH"], "HOME": str(home), "PIPKIN_OUTPUT_DIR": str(output),
                "PIPKIN_RETENTION": "zdr", "PIPKIN_ZDR_TMPFS": ram,
                "PIPKIN_MODEL": "fixture", "PIPKIN_ZDR_BASE_URL": endpoint, "LISTEN_URL": web,
            }
            status = subprocess.run([binary, "--retention-status"], env=env, capture_output=True, text=True)
            if status.returncode:
                raise RuntimeError("ZDR preflight failed: " + status.stderr)
            assert json.loads(status.stdout)["filesystem_write_confinement"]
            assert not list(pathlib.Path(ram).iterdir()), "preflight session leaked"

            bad = subprocess.run([binary, "--retention-status"],
                                 env=dict(env, PIPKIN_ZDR_TMPFS=str(disk)), capture_output=True)
            assert bad.returncode != 0, "disk scratch accepted"
            proc = subprocess.Popen([binary, "--web", str(workspace)], env=env,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
            try:
                for _ in range(100):
                    try:
                        with urllib.request.urlopen(web + "/prompt", timeout=1) as response:
                            assert response.headers["Cache-Control"] == "no-store"
                            token = re.search(r'name="csrf" value="([^"]+)"', response.read().decode())[1]
                        break
                    except OSError:
                        if proc.poll() is not None:
                            raise RuntimeError(proc.stderr.read().decode())
                        time.sleep(.1)
                else:
                    raise RuntimeError("web launch timed out")
                form = urllib.parse.urlencode({"csrf": token, "prompt": "fixture-private-prompt"}).encode()
                request = urllib.request.Request(web + "/prompt", data=form,
                    headers={"Accept": "application/json", "Content-Type": "application/x-www-form-urlencoded"})
                with urllib.request.urlopen(request, timeout=10) as response:
                    assert json.load(response)["reply"] == "fixture-private-reply"
                try:
                    urllib.request.urlopen(web + "/copy", data=b"", timeout=2)
                    raise AssertionError("export allowed")
                except urllib.error.HTTPError as exc:
                    assert exc.code == 403
                assert list(pathlib.Path(ram).glob("pipkin-zdr-*/outputs/.pipkin/conversations/*/*.json"))
                assert list(home.iterdir()) == []
                assert [p.name for p in output.iterdir()] == ["sentinel"]
                assert (workspace / "fixture.txt").read_text() == "original"
                assert [p.name for p in workspace.iterdir()] == ["fixture.txt"]
            finally:
                proc.terminate()
                proc.wait(timeout=10)
                proc.stderr.close()
            assert not list(pathlib.Path(ram).iterdir()), "session left behind"
            print("Live ZDR smoke passed")
    finally:
        provider.shutdown()
        provider.server_close()


if __name__ == "__main__":
    main()
