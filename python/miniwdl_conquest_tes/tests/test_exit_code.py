"""A failed WDL task reports the exit code of the task's own executor.

TES gateways may add executors before the task's own (e.g. a setup or a
decryption step), and a TES server may retry a task, adding a task log per
attempt. The exit code of the task's command is the one of the last
executor that has one, in the last task log. A task in EXECUTOR_ERROR
failed, so it never reports 0, which miniwdl would take as success.
"""

import logging

import pytest
import tes

import miniwdl_conquest_tes as plugin
from miniwdl_conquest_tes import exit_code as plugin_exit_code

LOG = logging.getLogger("test")


def executor_log(exit_code):
    return tes.ExecutorLog(exit_code=exit_code)


def task_with(*task_logs):
    """A FULL-view task whose task logs hold executor logs with these codes."""
    return tes.Task(
        state="EXECUTOR_ERROR",
        logs=[tes.TaskLog(logs=[executor_log(c) for c in codes]) for codes in task_logs],
    )


class FakeClient:
    def __init__(self, task=None, error=None):
        self.task = task
        self.error = error
        self.views = []

    def get_task(self, task_id, view="MINIMAL"):
        self.views.append(view)
        if self.error:
            raise self.error
        return self.task


def backend(client):
    b = plugin.ConquestTESContainer.__new__(plugin.ConquestTESContainer)
    b._tes_client = client
    return b


@pytest.mark.parametrize(
    "task_logs, expected",
    [
        # a gateway's setup executor at index 0 succeeded, the task's own failed
        ([[0, 1]], 1),
        # a single executor: unchanged
        ([[3]], 3),
        # several executors: the last one's code
        ([[0, 0, 7]], 7),
        # the last executor has no code yet (e.g. it never ran): the last with one
        ([[0, 2, None]], 2),
        # several task logs (retries): the last one counts
        ([[5], [0, 1]], 1),
    ],
)
def test_last_executor_exit_code(task_logs, expected):
    client = FakeClient(task_with(*task_logs))

    assert backend(client)._fetch_exit_code("t1") == expected
    assert client.views == ["FULL"]


@pytest.mark.parametrize(
    "task",
    [
        tes.Task(state="EXECUTOR_ERROR"),
        tes.Task(state="EXECUTOR_ERROR", logs=[]),
        task_with([]),
        task_with([None]),
        task_with([None, None]),
        # the last task log has no code: earlier attempts don't stand in for it
        task_with([4], [None]),
    ],
)
def test_no_exit_code_reports_generic_failure(task):
    assert backend(FakeClient(task))._fetch_exit_code("t1") == 1


@pytest.mark.parametrize(
    "task_logs",
    [
        # 0 in EXECUTOR_ERROR would count as success
        [[0]],
        # the task's own executor failed without a code after a setup step
        [[0, None]],
        [[None, 0]],
        # the last attempt's 0 doesn't hide that the task failed
        [[1], [0]],
    ],
)
def test_zero_exit_code_reports_generic_failure(task_logs):
    assert backend(FakeClient(task_with(*task_logs)))._fetch_exit_code("t1") == 1


@pytest.mark.parametrize(
    "task_logs, expected",
    [([[0, None]], 0), ([[None, 0]], 0), ([[1], [0]], 0), ([[2, None]], 2), ([[1], []], None)],
)
def test_helper_returns_last_code_as_reported(task_logs, expected):
    assert plugin_exit_code.last_executor_exit_code(task_with(*task_logs)) == expected


def test_unreadable_task_reports_generic_failure():
    client = FakeClient(error=RuntimeError("endpoint down"))

    assert backend(client)._fetch_exit_code("t1") == 1


def test_resolve_exit_code_uses_the_tasks_own_executor():
    # 7, not the fallback 1, so the test shows the code is passed on
    client = FakeClient(task_with([0, 7]))

    assert backend(client)._resolve_exit_code(LOG, "t1", "EXECUTOR_ERROR") == 7
