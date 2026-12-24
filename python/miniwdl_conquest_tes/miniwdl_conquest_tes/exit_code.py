"""The exit code of a TES task's own executor."""

from typing import Optional

import tes


def last_executor_exit_code(task: tes.Task) -> Optional[int]:
    """Return the exit code of the last executor that has one, or None.

    Only the task's last task log counts: a TES server adds one per attempt,
    and earlier attempts say nothing about the last. In it, the last
    executor with an exit code wins: gateways may add executors before the
    task's own (e.g. a setup or a decryption step), and an executor that
    never ran has none.
    """
    if not task.logs:
        return None
    for executor_log in reversed(task.logs[-1].logs or []):
        if executor_log.exit_code is not None:
            return int(executor_log.exit_code)
    return None
