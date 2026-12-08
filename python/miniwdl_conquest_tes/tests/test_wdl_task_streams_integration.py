"""A WDL run through the plugin reports its tasks' stdout and stderr to TES.

miniwdl runs a WDL task with this plugin against a minimal TES server that
executes each executor's command locally with bash (shared-workspace mode,
so paths are the same on both sides) and records what the executor printed,
as a TES backend's FULL view reports it. Conquest stores exactly these
executor logs when a task ends and names them in the WES task log
(internal/tasklogs, internal/api/wes); the WDL outputs check that
``stdout()`` and ``stderr()`` still read the task's stream files.
"""

import json
import logging
import subprocess
import threading
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

import WDL
import WDL.runtime
from WDL.runtime import config

import miniwdl_conquest_tes as plugin

WDL_SOURCE = """
version 1.0

task hello {
  input {
    Int rc = 0
  }
  command <<<
    echo "hello stdout"
    echo "hello stderr" >&2
    exit ~{rc}
  >>>
  output {
    String out = read_string(stdout())
    String err = read_string(stderr())
  }
  runtime {
    docker: "ubuntu:22.04"
    returnCodes: [0, 3]
  }
}
"""


class FakeTES:
    """A TES server that runs executors locally and keeps their output."""

    def __init__(self):
        self.tasks = {}
        fake = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def _send(self, body):
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                task_id = str(uuid.uuid4())
                fake.tasks[task_id] = fake.execute(body)
                self._send({"id": task_id})

            def do_GET(self):
                task_id = self.path.split("?")[0].rsplit("/", 1)[-1]
                self._send(fake.tasks[task_id])

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def execute(self, body):
        (executor,) = body["executors"]
        result = subprocess.run(
            executor["command"], cwd=executor.get("workdir"), capture_output=True, text=True, timeout=60
        )
        return {
            "state": "COMPLETE" if result.returncode == 0 else "EXECUTOR_ERROR",
            "executors": body["executors"],
            "logs": [{"logs": [{"exit_code": result.returncode, "stdout": result.stdout, "stderr": result.stderr}]}],
        }


@pytest.fixture
def tes(monkeypatch):
    fake = FakeTES()
    monkeypatch.setenv("CONQUEST_INTERNAL_TES_URL", fake.url)
    monkeypatch.setenv("CONQUEST_TES_POLL_INTERVAL", "0.05")
    monkeypatch.delenv("CONQUEST_WDL_TASK_STAGING", raising=False)
    monkeypatch.setattr(plugin.ConquestTESContainer, "_resource_limits", {})
    monkeypatch.setattr(plugin.ConquestTESContainer, "_s3_work_uri", "")
    yield fake
    fake.server.shutdown()


def run_task(tmp_path, rc):
    doc = WDL.parse_document(WDL_SOURCE)
    doc.typecheck()
    cfg = config.Loader(logging.getLogger("test"))
    cfg.override({"scheduler": {"container_backend": "conquest_tes"}})
    inputs = WDL.values_from_json({"rc": rc}, doc.tasks[0].available_inputs)
    _, outputs = WDL.runtime.run(cfg, doc.tasks[0], inputs, run_dir=str(tmp_path / "runs"))
    return WDL.values_to_json(outputs)


@pytest.mark.parametrize("rc", [0, 3])
def test_task_streams_reach_the_tes_executor_log(tes, tmp_path, rc):
    outputs = run_task(tmp_path, rc)

    # stdout() and stderr() still read the task's stream files
    assert outputs == {"out": "hello stdout", "err": "hello stderr"}
    # and the executor reported both streams and the exit code to TES
    (task,) = tes.tasks.values()
    log = task["logs"][0]["logs"][0]
    assert log["stdout"] == "hello stdout\n"
    assert log["stderr"] == "hello stderr\n"
    assert log["exit_code"] == rc
