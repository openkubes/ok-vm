#!/usr/bin/env python3
"""Run a bounded integration test and reclaim only its own process group."""

import os
import signal
import subprocess
import sys
import time


def signal_group(group, signum):
    try:
        os.killpg(group, signum)
        return True
    except ProcessLookupError:
        return False


def main():
    process = subprocess.Popen(sys.argv[2:], start_new_session=True)
    try:
        try:
            result = process.wait(timeout=int(sys.argv[1]))
        except subprocess.TimeoutExpired:
            print("Integration test timed out", file=sys.stderr)
            result = 124
    finally:
        if signal_group(process.pid, signal.SIGTERM):
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                pass
            if signal_group(process.pid, signal.SIGKILL):
                for _ in range(50):
                    if not signal_group(process.pid, 0):
                        break
                    time.sleep(0.1)
                else:
                    sys.exit("The integration test's process group was not restored")
        process.wait()
    return result


if __name__ == "__main__":
    sys.exit(main())
