"""The TES executor reports a WDL task's stdout and stderr.

WDL's ``stdout()`` and ``stderr()`` read the task's stream files, so the
executor writes each stream to its file and, at the same time, to its own
stream, where TES backends pick it up for the task's FULL view.
"""

import logging
import os
import shutil
import subprocess

import pytest

from WDL.runtime import config

import miniwdl_conquest_tes as plugin
from miniwdl_conquest_tes import s3stage

LOG = logging.getLogger("test")

#: A task command that prints to both streams and fails with its own code.
COMMAND = "echo to-out; echo to-err >&2; printf 'no newline'; exit 3"


def run(script, shell="bash"):
    """Run an executor script the way a TES backend would."""
    return subprocess.run([shell, "-c", script], capture_output=True, text=True, timeout=30)


@pytest.fixture
def shared(tmp_path, monkeypatch):
    """A task in shared-workspace mode; its paths are local paths."""
    monkeypatch.setattr(plugin.ConquestTESContainer, "_s3_work_uri", "")
    host_dir = tmp_path / "call-hello"
    host_dir.mkdir()
    c = plugin.ConquestTESContainer(config.Loader(LOG), "call-hello", str(host_dir))
    c.runtime_values = {"docker": "ubuntu:22.04"}
    (host_dir / "command").write_text(COMMAND)
    return c


@pytest.mark.parametrize("shell", ["bash", "sh"])
def test_tee_streams_keeps_files_streams_and_exit_code(tmp_path, shell):
    # "sh" checks that the code is POSIX shell where sh isn't bash (e.g.
    # dash on Debian and Ubuntu, as in CI)
    if shell == "sh" and os.path.basename(os.path.realpath(shutil.which("sh") or "")) == "bash":
        pytest.skip("sh is bash here")
    out, err = tmp_path / "out.txt", tmp_path / "err.txt"
    script = plugin._tee_streams(f"{shell} -c {plugin._shell_quote(COMMAND)}", str(out), str(err))

    result = run(script + "; echo rc=$?", shell=shell)

    assert result.stdout == "to-out\nno newlinerc=3\n"
    assert result.stderr == "to-err\n"
    assert out.read_text() == "to-out\nno newline"
    assert err.read_text() == "to-err\n"


@pytest.mark.parametrize("code", [0, 1, 127, 255])
def test_tee_streams_passes_every_exit_code_on(tmp_path, code):
    script = plugin._tee_streams(f"sh -c 'exit {code}'", str(tmp_path / "o"), str(tmp_path / "e"))

    assert run(script).returncode == code


def test_tee_streams_quotes_the_stream_paths(tmp_path):
    out, err = tmp_path / "it's out.txt", tmp_path / "$(touch pwned) err.txt"
    script = plugin._tee_streams("echo a; echo b >&2", str(out), str(err))

    run(script)

    assert out.read_text() == "a\n" and err.read_text() == "b\n"
    assert not (tmp_path / "pwned").exists()


@pytest.mark.skipif(not os.path.isdir("/proc/self/fd"), reason="needs /proc/self/fd")
def test_tee_streams_holds_no_extra_descriptors_in_the_command(tmp_path):
    # a command that leaves a background child holding only fd 4 or 5 must
    # not keep the executor waiting
    script = plugin._tee_streams("ls /proc/self/fd", str(tmp_path / "o"), str(tmp_path / "e"))

    result = run(script)

    assert result.returncode == 0
    fds = result.stdout.split()
    assert "0" in fds and "4" not in fds and "5" not in fds


def test_shared_workspace_task_reports_its_streams(shared):
    task = shared._build_tes_task(COMMAND)

    assert task.executors[0].command[:2] == ["bash", "-c"]
    result = run(task.executors[0].command[2])

    assert result.returncode == 3
    assert result.stdout == "to-out\nno newline"
    assert result.stderr == "to-err\n"
    # WDL's stdout() and stderr() read these files
    assert open(shared.host_stdout_txt()).read() == "to-out\nno newline"
    assert open(shared.host_stderr_txt()).read() == "to-err\n"


def test_s3_task_reports_its_streams(tmp_path, monkeypatch):
    monkeypatch.setattr(plugin.ConquestTESContainer, "_s3_work_uri", "s3://b/run/work/wdl")
    monkeypatch.setattr(plugin.ConquestTESContainer, "_s3_client", object())
    monkeypatch.setattr(plugin.ConquestTESContainer, "_s3_index", s3stage.Index())
    host_dir = tmp_path / "runs" / "call-hello"
    host_dir.mkdir(parents=True)
    c = plugin.ConquestTESContainer(config.Loader(LOG), "call-hello", str(host_dir))
    c.runtime_values = {"docker": "ubuntu:22.04"}

    task = c._build_s3_task(LOG, COMMAND)
    # the TES server stages the command; move the container dir to tmp_path
    root = tmp_path / "c"
    (root / "in").mkdir(parents=True)
    (root / "in" / "command").write_text(COMMAND)
    result = run(task.executors[0].command[2].replace(c.container_dir, str(root)))

    assert result.returncode == 3
    assert result.stdout == "to-out\nno newline"
    assert result.stderr == "to-err\n"
    assert (root / "streams" / "stdout.txt").read_text() == "to-out\nno newline"
    assert (root / "streams" / "stderr.txt").read_text() == "to-err\n"


@pytest.mark.parametrize("shell", ["bash", "sh"])
@pytest.mark.parametrize("broken", ["out", "err"])
def test_tee_streams_fails_when_a_stream_file_is_not_written(tmp_path, shell, broken):
    # stdout() and stderr() must not read a short file from a task that
    # "succeeded"; /dev/full refuses every write, like a full disk
    paths = {"out": str(tmp_path / "o"), "err": str(tmp_path / "e"), broken: "/dev/full"}
    script = plugin._tee_streams("echo a; echo b >&2", paths["out"], paths["err"])

    assert run(script, shell=shell).returncode == 1


def test_tee_streams_keeps_a_failing_command_status_when_tee_fails(tmp_path):
    script = plugin._tee_streams("echo a; sh -c 'exit 3'", "/dev/full", str(tmp_path / "e"))

    assert run(script).returncode == 3


def test_tee_streams_waits_for_background_output(tmp_path):
    # a background process that keeps the command's streams keeps the code
    # running (the price of complete stream files); one that redirects its
    # output doesn't
    out = tmp_path / "o"
    script = plugin._tee_streams(
        "(sleep 1; echo late) & (sleep 30 >/dev/null 2>&1 &); echo now", str(out), str(tmp_path / "e")
    )

    result = run(script)

    assert result.returncode == 0
    assert out.read_text() == "now\nlate\n"


def test_tee_streams_fails_without_tee(tmp_path):
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    for tool in ("bash", "sh", "echo"):
        os.symlink(shutil.which(tool), bin_dir / tool)
    script = plugin._tee_streams("echo a; echo b >&2", str(tmp_path / "o"), str(tmp_path / "e"))

    result = subprocess.run(
        [str(bin_dir / "bash"), "-c", script], capture_output=True, text=True, timeout=30, env={"PATH": str(bin_dir)}
    )

    assert result.returncode != 0
