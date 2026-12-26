#!/usr/bin/env python3
"""Observe a local, instrumented Linux component test. Inputs are synthetic."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time


def rss(pid):
    try:
        for line in Path(f"/proc/{pid}/status").read_text().splitlines():
            if line.startswith("VmRSS:"):
                return int(line.split()[1])
    except OSError:
        pass
    return 0


def children(pid):
    # Some kernels omit /proc/PID/task/TID/children.
    # Check only the numeric parent field and keep only direct descendants.
    ids = set()
    for name in os.listdir("/proc"):
        if not name.isdecimal():
            continue
        try:
            stat = Path("/proc", name, "stat").read_text()
            if int(stat.rsplit(")", 1)[1].split()[1]) == pid:
                ids.add(int(name))
        except (OSError, ValueError, IndexError, UnicodeError):
            continue
    return ids


root = Path(__file__).resolve().parents[1]
with tempfile.TemporaryDirectory() as directory:
    data = Path(directory)
    binary = data / "profile.test"
    subprocess.run([sys.executable, str(root/"tools/ocr_samples.py"), directory], check=True)
    subprocess.run(["go", "test", "-c", "-trimpath", "-buildvcs=false", "-ldflags=-s -w",
                    "-o", str(binary), "./internal/fox"], cwd=root, check=True,
                   env={**os.environ, "CGO_ENABLED": "0"})
    cpus = sorted(os.sched_getaffinity(0))[:2]
    proc = subprocess.Popen([str(binary), "-test.run=^TestLocalProfile$", "-test.v"],
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                            env={"GOMAXPROCS": "2", "FOX_SYNTHETIC_SAMPLES": directory,
                                 "LANG": "C.UTF-8", "PATH": "/usr/bin:/bin", "TMPDIR": directory},
                            preexec_fn=lambda: os.sched_setaffinity(0, cpus))
    group_peak = child_peak = 0
    observed = set()
    while proc.poll() is None:
        kids = children(proc.pid)
        observed.update(kids)
        child = sum(rss(pid) for pid in kids)
        group_peak = max(group_peak, child + rss(proc.pid))
        child_peak = max(child_peak, child)
        time.sleep(.01)
    print(proc.stdout.read().strip())
    print(f"cpus={cpus} observed_children={len(observed)} sampled_sum_peak_KiB={group_peak} "
          f"sampled_child_peak_KiB={child_peak}")
    if proc.returncode == 0 and len(observed) != 12:
        sys.exit("子进程采样不完整，请复测")
    sys.exit(proc.returncode)
