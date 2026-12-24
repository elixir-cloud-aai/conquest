"""The exit code of a TES task's own executor."""

from typing import Any, Optional


def last_executor_exit_code(task: Any) -> Optional[int]:
    """Return the exit code of the last executor that has one, or None.

    Only the task's last task log counts: a TES server adds one per attempt,
    and earlier attempts say nothing about the last. In it, the last
    executor with an exit code wins: gateways may add executors before the
    task's own (e.g. a setup or a decryption step), and an executor that
    never ran has none.
    """
    task_logs = getattr(task, "logs", None) or []
    if not task_logs:
        return None
    for executor_log in reversed(getattr(task_logs[-1], "logs", None) or []):
        code = getattr(executor_log, "exit_code", None)
        if code is not None:
            return int(code)
    return None
