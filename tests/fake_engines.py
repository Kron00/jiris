"""Detectors without hardware for test_detect.py. The worker loads this in place of engines.py.

FAKE_ENGINES is a folder. A file with the name of a kind in it says how that kind behaves:
missing: works. "fail": does not load. "crash": dies like a bad driver at the next picture.
"hang": never answers. "slow": takes 3 seconds to start.
"""
import json
import os
import signal
import time


def _how(kind):
    try:
        with open(os.path.join(os.environ["FAKE_ENGINES"], kind), encoding="utf-8") as f:
            return f.read().strip()
    except FileNotFoundError:
        return ""


class Engine:
    def __init__(self, job, model):
        self.kind, self.size, self.name = job["kind"], model.size, f"Fake {job['kind']}"
        self.pictures = 0
        if _how(self.kind) == "fail":
            raise RuntimeError("fake: does not load")
        if _how(self.kind) == "slow":
            time.sleep(3)

    def infer(self, data, width, height):
        assert len(data) == width * height * 3
        self.pictures += 1
        if self.pictures > 7:  # the first ones are the check at the start
            if _how(self.kind) == "crash":
                os.kill(os.getpid(), signal.SIGSEGV)
            if _how(self.kind) == "hang":
                time.sleep(1000)
        print("a library that prints to stdout")
        # The first byte of the picture comes back, so the tests see that no answers are mixed up.
        return [{"label": "person", "score": data[0] / 255, "box": [0, 0, 0.5, 0.5]}]


def load(job, model):
    log = os.environ.get("FAKE_LOG")
    if log:
        with open(log, "a", encoding="utf-8") as f:
            f.write(json.dumps([job["kind"], model.size]) + "\n")
    return Engine(job, model)
