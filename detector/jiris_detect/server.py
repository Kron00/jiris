"""The server: talks to the recorder, picks a detector, and replaces it when it fails.

It uses only Python's standard library. Drivers run in worker.py, one process per detector.
"""
import asyncio
import contextlib
import fcntl
import grp
import json
import logging
import os
import signal
import struct
import sys
import time
from dataclasses import dataclass, field

from . import hardware
from .models import CORAL, LABELS, ORDER, SIZES, candidates
from .pack import pack_dir

log = logging.getLogger("jiris-detect")
HERE = os.path.dirname(os.path.abspath(__file__))

LOOK_EVERY = 2.0  # seconds between looks at /sys. That costs about a millisecond.
GONE_AFTER = 3.0  # a Coral leaves the bus for a moment when its firmware starts
STOPGAP_AFTER = 5.0  # a GPU can compile for a minute at its first start. The CPU helps out.
START_LIMIT = {"cpu": 60.0}
START_LIMIT_OTHER = 180.0
PICTURE_LIMIT = {"cpu": 20.0}
PICTURE_LIMIT_OTHER = 5.0
RETRY_FIRST, RETRY_MAX = 30.0, 600.0
NO_DETECTOR_AFTER = 10.0  # a picture does not wait longer than this for a detector
AHEAD = 8  # pictures that one client may send before it reads answers
CLIENTS = 16


class BadInput(Exception):
    pass


class WorkerFailed(Exception):
    pass


@dataclass(eq=False)
class Detector:
    device: hardware.Device
    id: str
    name: str
    state: str = "unused"
    problem: str | None = None
    ms: float | None = None
    fails: int = 0
    retry_at: float = 0.0
    good_since: float = 0.0
    seen: float = 0.0
    tried: str = ""  # signature at the last start
    model: str | None = None  # of the settings when it failed: other settings are a new chance

    def status(self):
        return {"id": self.id, "kind": self.device.kind, "name": self.name, "state": self.state,
                "problem": self.problem, "ms": self.ms}


@dataclass
class Picture:
    client: "Client"
    id: object
    width: int
    height: int
    data: bytes
    since: float


@dataclass(eq=False)
class Client:
    reader: asyncio.StreamReader
    writer: asyncio.StreamWriter
    out: asyncio.Queue = field(default_factory=asyncio.Queue)
    room: asyncio.Semaphore = field(default_factory=lambda: asyncio.Semaphore(AHEAD))
    open: bool = True

    def send(self, message, answer=False):
        if self.open:
            self.out.put_nowait((message, answer))


class Worker:
    """A running worker.py."""

    def __init__(self, detector, wanted):
        self.detector, self.wanted = detector, wanted
        self.process = None
        self.info = None

    async def start(self, bundle, cache):
        device = self.detector.device
        job = {"kind": device.kind, "key": device.key, "name": device.name, "wanted": self.wanted,
               "models": candidates(device.kind, self.wanted), "bundle": bundle, "cache": cache,
               "pack": pack_dir()}
        self.process = await asyncio.create_subprocess_exec(
            sys.executable, "-I", "-B", os.path.join(HERE, "worker.py"), json.dumps(job),
            stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.PIPE, limit=1 << 20)
        # Bigger pipe buffer avoids 64 KB ping-pong context switches on 300 KB - 1.2 MB pictures.
        pipe = self.process.stdin.transport.get_extra_info("pipe")
        if pipe is not None and hasattr(fcntl, "F_SETPIPE_SZ"):
            with contextlib.suppress(OSError, ValueError):
                fcntl.fcntl(pipe.fileno(), fcntl.F_SETPIPE_SZ, 1 << 20)
        answer = await self._answer(START_LIMIT.get(device.kind, START_LIMIT_OTHER))
        self.info = answer["ready"]
        return self

    async def _answer(self, limit):
        try:
            line = await asyncio.wait_for(self.process.stdout.readline(), limit)
        except TimeoutError:
            raise WorkerFailed(f"timeout: no answer in {limit:.0f} s") from None
        if not line.endswith(b"\n"):
            with contextlib.suppress(TimeoutError):
                await asyncio.wait_for(self.process.wait(), 2)
            code = self.process.returncode
            how = signal.Signals(-code).name if code is not None and code < 0 else f"exit {code}"
            raise WorkerFailed(f"crashed: {how}")
        answer = json.loads(line)
        if "failed" in answer:
            raise WorkerFailed(answer["failed"])
        return answer

    async def infer(self, picture):
        limit = PICTURE_LIMIT.get(self.detector.device.kind, PICTURE_LIMIT_OTHER)
        try:
            stdin = self.process.stdin
            stdin.write(struct.pack("<II", picture.width, picture.height))
            stdin.write(picture.data)
            await asyncio.wait_for(stdin.drain(), limit)
        except TimeoutError:
            raise WorkerFailed(f"timeout: no answer in {limit:.0f} s") from None
        except (ConnectionError, OSError):
            pass  # it died. _answer finds out how.
        return await self._answer(limit)

    async def stop(self):
        if self.process and self.process.returncode is None:
            with contextlib.suppress(ProcessLookupError):
                self.process.kill()
            # A process that hangs inside a kernel driver cannot die. Do not wait for it.
            with contextlib.suppress(TimeoutError):
                await asyncio.wait_for(self.process.wait(), 3)


class Server:
    def __init__(self, path, bundle, cache=None, root="/"):
        self.path, self.bundle, self.cache, self.root = path, bundle, cache, root
        self.order = list(ORDER)
        self.model = None
        self.detectors = {}  # by (kind, key)
        self.active = None  # the Worker in use
        self.starting = {}  # Task by Detector: the best one, and the CPU while that one is slow
        self.started = 0.0
        self.stopping = set()
        self.pictures = asyncio.Queue()
        self.clients = set()
        self.wake = asyncio.Event()  # something changed: look now
        self.ready = asyncio.Event()  # there is an active worker
        self.last_status = None
        self.size = (320, 320)

    # What the recorder sees

    def status(self):
        kinds = {k: i for i, k in enumerate(ORDER)}
        known = sorted(self.detectors.values(), key=lambda d: (kinds[d.device.kind], d.id))
        active = self.active
        return {"active": active.detector.device.kind if active else None,
                "model": active.info["model"] if active else None,
                "width": self.size[0], "height": self.size[1], "labels": LABELS,
                "detectors": [d.status() for d in known]}

    def tell(self):
        """Sends the status to everyone when something other than a time changed."""
        status = self.status()
        same = dict(status, detectors=[dict(d, ms=None) for d in status["detectors"]])
        if same != self.last_status:
            self.last_status = same
            for client in self.clients:
                client.send(status)

    # Which detector

    def _look(self, now):
        # Nothing in here may stop the server, whatever an odd PC has in /sys.
        try:
            devices = hardware.scan(self.root, pack_dir())
        except Exception:  # noqa: BLE001
            log.exception("cannot look for detectors")
            devices = [hardware.Device("cpu", "cpu", "CPU")]
        for device in devices:
            key = (device.kind, device.key)
            d = self.detectors.get(key)
            if d is None:
                used = {x.id for x in self.detectors.values()}
                number = next(n for n in range(1000) if f"{device.kind}:{n}" not in used)
                d = self.detectors[key] = Detector(device, f"{device.kind}:{number}", device.name)
                log.info("found %s: %s%s", d.id, d.name,
                         f" ({device.problem})" if device.problem else "")
            # Plugged in again, or its firmware runs only now: one more try at once.
            if d.fails == 1 and device.signature != d.tried:
                d.retry_at, d.tried = now, device.signature
            changed = device.problem != d.device.problem
            d.device, d.seen = device, now
            if self._in_use(d):
                continue
            if device.problem:
                missing = device.problem.startswith(("no_driver", "no_runtime"))
                d.state, d.problem = "missing_driver" if missing else "failed", device.problem
            elif changed or d.model != self.model and d.fails:
                d.state, d.problem, d.fails, d.retry_at = "unused", None, 0, 0.0
        for key, d in list(self.detectors.items()):
            if d in self.starting:
                continue
            if now - d.seen >= GONE_AFTER:
                log.info("%s is gone", d.id)
                del self.detectors[key]

    def _in_use(self, d):
        return bool(self.active and self.active.detector is d) or d in self.starting

    def _place(self, d):
        """Smaller is better."""
        order = [k for k in self.order if k in ORDER]
        if "cpu" not in order:
            order.append("cpu")  # there is always something that detects
        kind = d.device.kind
        return (order.index(kind) if kind in order else len(ORDER), d.id)

    def _wanted(self, now):
        """The detectors that could run now, best first."""
        able = [d for d in self.detectors.values() if self._place(d)[0] < len(ORDER)
                and not d.device.problem and d.retry_at <= now]
        return sorted(able, key=self._place)

    def _failed(self, d, problem):
        now = time.monotonic()
        # One failure after a long good time is not the same as a detector that never works.
        if d.good_since and now - d.good_since > RETRY_MAX:
            d.fails = 0
        d.fails += 1
        d.good_since = 0.0
        # The CPU is the last one. It has nothing to hand over to, so it tries again soon.
        first = 2.0 if d.device.kind == "cpu" else RETRY_FIRST
        d.retry_at = now + min(first * 2 ** (d.fails - 1), RETRY_MAX if first > 2 else 30.0)
        d.state, d.problem, d.ms, d.model = "failed", problem, None, self.model
        log.warning("%s failed: %s", d.id, problem)

    async def _start(self, d):
        """Starts a detector, and puts it in the place of the active one when it works."""
        if self.stopping:  # a Coral opens only once
            await asyncio.wait(self.stopping)
        d.tried = d.device.signature
        worker = Worker(d, self.model)
        try:
            await worker.start(self.bundle, self.cache)
        except WorkerFailed as e:
            await worker.stop()
            return self._failed(d, str(e))
        except BaseException:
            await worker.stop()
            raise
        old = self.active
        if old and self._place(old.detector) < self._place(d):
            return await worker.stop()  # it only had to help out, and the better one was faster
        self.active = worker
        d.state, d.problem, d.ms = "ready", None, worker.info["ms"]
        d.name = worker.info["name"] or d.name
        d.good_since = time.monotonic()
        self.size = (worker.info["width"], worker.info["height"])
        self.ready.set()
        log.info("%s detects with %s, %.1f ms", d.id, worker.info["model"], d.ms)
        if old:
            if old.detector is not d:
                old.detector.state = "unused"
            self._retire(old)

    def _retire(self, worker):
        task = asyncio.ensure_future(worker.stop())
        self.stopping.add(task)
        task.add_done_callback(self.stopping.discard)

    def _drop_active(self, problem=None):
        worker, self.active = self.active, None
        self.ready.clear()
        if problem:
            self._failed(worker.detector, problem)
        else:
            worker.detector.state = "unused"
        self._retire(worker)
        self.wake.set()

    async def _manage(self):
        """Keeps the best detector that works in use."""
        while True:
            self.wake.clear()
            now = time.monotonic()
            self._look(now)
            if self.active:
                d = self.active.detector
                if d not in self.detectors.values():
                    self._drop_active()  # unplugged
                elif d.device.problem:
                    self._drop_active(d.device.problem)
                elif self.active.process.returncode is not None:
                    self._drop_active("crashed: while it had nothing to do")
            self._begin(now)
            self.tell()
            with contextlib.suppress(TimeoutError):
                await asyncio.wait_for(self.wake.wait(), LOOK_EVERY)

    def _begin(self, now):
        """Starts a better detector than the active one, if there is one."""
        wanted = self._wanted(now)
        if self.starting:
            slow = not self.active and now - self.started > STOPGAP_AFTER
            wanted = [d for d in wanted if d.device.kind == "cpu"] if slow else []
        for d in wanted:
            if d in self.starting:
                return
            if self.active and self.active.detector is d:
                kind = d.device.kind
                if candidates(kind, self.active.wanted) == candidates(kind, self.model):
                    return  # nothing better can run
                # Another model. The old one goes on until the new one is ready.
                if kind in CORAL:
                    self._drop_active()
            self.started = now
            task = self.starting[d] = asyncio.ensure_future(self._start(d))
            task.add_done_callback(lambda task, d=d: self._started(d, task))
            return

    def _started(self, d, task):
        del self.starting[d]
        if not task.cancelled() and task.exception():
            log.error("a bug while %s starts", d.id, exc_info=task.exception())
            self._failed(d, "bug: see the log")
        self.wake.set()

    # Pictures

    async def _detect(self):
        while True:
            picture = await self.pictures.get()
            if not picture.client.open:
                continue
            for _ in range(2):  # when a detector fails, the next one gets the same picture
                answer = await self._try(picture)
                if "boxes" in answer or answer["error"] == "no_detector":
                    break
            else:
                log.warning("two detectors failed with the same picture")
            picture.client.send({"id": picture.id, **answer}, answer=True)

    async def _try(self, picture):
        if not self.active:
            left = NO_DETECTOR_AFTER - (time.monotonic() - picture.since)
            with contextlib.suppress(TimeoutError):
                await asyncio.wait_for(self.ready.wait(), max(left, 0))
        worker = self.active
        if not worker:
            return {"error": "no_detector"}
        try:
            answer = await worker.infer(picture)
        except WorkerFailed as e:
            if self.active is worker:
                self._drop_active(str(e))
            return {"error": "detector_failed"}
        d = worker.detector
        d.ms = round(0.9 * (d.ms or answer["ms"]) + 0.1 * answer["ms"], 1)
        return {"ms": answer["ms"], "boxes": answer["boxes"]}

    # Clients

    async def _client(self, reader, writer):
        client = Client(reader, writer)
        if len(self.clients) >= CLIENTS:
            log.warning("too many clients")
            writer.close()
            return
        if not self.active:  # right after the start. The first status should be a useful one.
            with contextlib.suppress(TimeoutError):
                await asyncio.wait_for(self.ready.wait(), NO_DETECTOR_AFTER)
        self.tell()  # the others now, so that this one does not get the same twice
        self.clients.add(client)
        client.send(self.status())
        sender = asyncio.ensure_future(self._send(client))
        try:
            while True:
                await self._message(client)
        except (BadInput, ValueError) as e:  # ValueError: a line that never ends, or broken JSON
            log.warning("closed a connection: %s", e)
        except (ConnectionError, asyncio.IncompleteReadError, EOFError):
            pass
        finally:
            client.open = False
            self.clients.discard(client)
            sender.cancel()
            writer.close()

    async def _send(self, client):
        try:
            while True:
                message, answer = await client.out.get()
                client.writer.write(json.dumps(message, separators=(",", ":")).encode() + b"\n")
                await client.writer.drain()
                if answer:
                    client.room.release()
        except ConnectionError:
            client.writer.close()

    async def _message(self, client):
        line = await client.reader.readline()
        if not line:
            raise EOFError
        message = json.loads(line)
        if not isinstance(message, dict):
            raise BadInput("a line that is not an object")
        if "configure" in message:
            return self._configure(message["configure"])
        width, height = message.get("width"), message.get("height")
        # Sizes of other models too: the detector can change while a picture is on its way.
        if type(width) is not int or type(height) is not int or (width, height) not in SIZES:
            raise BadInput(f"a picture of {str(width)[:20]}x{str(height)[:20]}")
        if not isinstance(message.get("id"), (int, str)):
            raise BadInput("a picture without an id")
        # With too many pictures on the way, the socket fills up and the client has to wait.
        await client.room.acquire()
        data = await client.reader.readexactly(width * height * 3)
        self.pictures.put_nowait(Picture(client, message["id"], width, height, data,
                                         time.monotonic()))

    def _configure(self, settings):
        if not isinstance(settings, dict):
            raise BadInput("configure is not an object")
        order, model = settings.get("order") or ORDER, settings.get("model") or None
        if not (isinstance(order, list) and all(isinstance(k, str) for k in order)):
            raise BadInput("order is not a list of kinds")
        if not (model is None or isinstance(model, str)):
            raise BadInput("model is not a name")
        if (order, model) != (self.order, self.model):
            log.info("settings: order %s, model %s", ",".join(order), model)
            self.order, self.model = order, model
            self.wake.set()

    # Start and end

    async def run(self):
        with contextlib.suppress(FileNotFoundError):
            os.unlink(self.path)
        old = os.umask(0o117)  # 0660
        try:
            server = await asyncio.start_unix_server(self._client, self.path, limit=1 << 16)
        finally:
            os.umask(old)
        with contextlib.suppress(KeyError, PermissionError):
            os.chown(self.path, -1, grp.getgrnam("jiris").gr_gid)
        jobs = [asyncio.ensure_future(self._manage()), asyncio.ensure_future(self._detect())]
        stop = asyncio.Event()
        for s in (signal.SIGTERM, signal.SIGINT):
            asyncio.get_running_loop().add_signal_handler(s, stop.set)
        stopped = asyncio.ensure_future(stop.wait())
        done, _ = await asyncio.wait([*jobs, stopped], return_when=asyncio.FIRST_COMPLETED)
        server.close()
        for task in done:
            if task is not stopped:
                task.result()  # a bug: end with its error, and systemd starts again


def main():
    logging.basicConfig(level=logging.INFO, format="%(message)s")
    path = os.environ.get("JIRIS_DETECT_SOCKET", "/run/jiris-detect/detect.sock")
    # The bundle is the folder above app/. From the repo, it is what `detector/build` made.
    bundle = os.environ.get("JIRIS_DETECT_BUNDLE") or os.path.dirname(os.path.dirname(HERE))
    cache = os.environ.get("CACHE_DIRECTORY")
    asyncio.run(Server(path, bundle, cache, os.environ.get("JIRIS_DETECT_ROOT", "/")).run())
