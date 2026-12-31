"""One detector in a process of its own. A crash in a driver ends only this process.

The server starts it with one JSON argument. It answers on stdout, one JSON line each:
{"ready": {...}} or {"failed": "code: detail"} first, then one answer for each picture.
A picture on stdin is width and height (two little-endian uint32), then the RGB bytes.
"""
import ctypes
import importlib.util
import json
import os
import signal
import struct
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))


def _engines(bundle):
    path = os.environ.get("JIRIS_DETECT_ENGINES")  # the tests bring their own
    if not path:
        sys.path.insert(0, os.path.join(bundle, "site"))
        path = os.path.join(HERE, "engines.py")
    spec = importlib.util.spec_from_file_location("jiris_engines", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _load(engines, job):
    from jiris_detect.models import MAX_MS, MAX_MS_OTHER, MODELS
    limit = MAX_MS.get(job["kind"], MAX_MS_OTHER)
    problems, slow = [], None
    for name in job["models"]:
        model = MODELS[name]
        try:
            engine = engines.load(job, model)
            blank = bytes([114]) * (model.size * model.size * 3)
            times = []
            for i in range(7):
                start = time.perf_counter()
                engine.infer(blank, model.size, model.size)
                if i > 1:  # the first ones still set things up
                    times.append((time.perf_counter() - start) * 1000)
        except Exception as e:  # noqa: BLE001 - every library has its own errors
            problems.append(f"{name}: {type(e).__name__}: {' '.join(str(e).split())[:300]}")
            continue
        ms = min(times)  # other programs make it slower, never faster
        if ms <= limit or job.get("wanted") == name:
            return name, engine, ms
        slow = (name, engine, ms)  # the list goes from big to small
    if slow:
        return slow
    raise RuntimeError("; ".join(problems))


def _read(stream, n):
    data = bytearray()
    while len(data) < n:
        part = stream.read(n - len(data))
        if not part:
            return None
        data += part
    return bytes(data)


def main():
    job = json.loads(sys.argv[1])
    ctypes.CDLL(None).prctl(1, signal.SIGKILL)  # PR_SET_PDEATHSIG: do not outlive the server
    # Libraries print to stdout too. Keep the pipe for the answers only.
    out = os.fdopen(os.dup(1), "w", encoding="utf-8")
    os.dup2(2, 1)

    def say(message):
        out.write(json.dumps(message, separators=(",", ":")) + "\n")
        out.flush()

    if job["kind"] == "cpu":
        os.nice(5)
    sys.path.insert(0, os.path.dirname(HERE))
    try:
        name, engine, ms = _load(_engines(job["bundle"]), job)
    except Exception as e:  # noqa: BLE001
        say({"failed": f"load_failed: {e}"})
        return 1
    say({"ready": {"model": name, "width": engine.size, "height": engine.size,
                   "name": engine.name, "ms": round(ms, 1)}})
    while head := _read(sys.stdin.buffer, 8):
        width, height = struct.unpack("<II", head)
        data = _read(sys.stdin.buffer, width * height * 3)
        if data is None:
            break
        start = time.perf_counter()
        try:
            boxes = engine.infer(data, width, height)
        except Exception as e:  # noqa: BLE001
            say({"failed": f"device_error: {type(e).__name__}: {' '.join(str(e).split())[:300]}"})
            return 1
        say({"ms": round((time.perf_counter() - start) * 1000, 1), "boxes": boxes})
    return 0


if __name__ == "__main__":
    code = main()
    sys.stdout.flush()
    os._exit(code)  # the cleanup of the driver libraries can hang
