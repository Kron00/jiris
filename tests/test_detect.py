"""Tests of detector/. They need no accelerator.

The server, the finder and the failover run with fake detectors and only Python. The tests of the
real models and libraries need the result of `detector/build` in detector/out (or
JIRIS_DETECT_BUNDLE), and are skipped without it. No test here ran on a real Coral.
"""
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DETECTOR = os.path.join(REPO, "detector")
BUNDLE = os.environ.get("JIRIS_DETECT_BUNDLE", os.path.join(DETECTOR, "out"))
HAS_BUNDLE = os.path.exists(os.path.join(BUNDLE, "manifest.json")) and sys.version_info[:2] == (3, 14)
sys.path.insert(0, DETECTOR)
from jiris_detect import hardware, models, pack  # noqa: E402

# The headers that the real libedgetpu was compiled with, for the fake one.
HEADERS = "https://raw.githubusercontent.com/tensorflow/tensorflow/v2.19.1/"


def write(path, text=""):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(text)


class Box:
    """A made-up PC: folders that look like /sys and /dev."""

    def __init__(self):
        self.root = tempfile.mkdtemp()
        write(self.root + "/proc/cpuinfo", "model name\t: Fake  CPU\n")

    def usb(self, plugged=True, product="089a", num="5", access=True):
        d = self.root + "/sys/bus/usb/devices/2-1"
        shutil.rmtree(d, ignore_errors=True)
        if plugged:
            write(d + "/idProduct", product + "\n")
            write(d + "/busnum", "2\n")
            write(d + "/devnum", num + "\n")
            write(d + "/idVendor", ("1a6e" if product == "089a" else "18d1") + "\n")
            node = f"{self.root}/dev/bus/usb/002/{int(num):03}"
            write(node)
            os.chmod(node, 0o600 if access else 0)

    def pci(self, slot, vendor, device, cls, driver=None):
        d = f"{self.root}/sys/bus/pci/devices/{slot}"
        for name, text in (("vendor", vendor), ("device", device), ("class", cls)):
            write(f"{d}/{name}", text + "\n")
        if driver:
            os.makedirs(f"{self.root}/sys/bus/pci/drivers/{driver}", exist_ok=True)
            os.symlink(f"{self.root}/sys/bus/pci/drivers/{driver}", d + "/driver")
        return d

    def coral_pcie(self, driver=True):
        d = self.pci("0000:03:00.0", "0x1ac1", "0x089a", "0x0880ff", "apex" if driver else None)
        if driver:
            os.makedirs(self.root + "/sys/class/apex/apex_0")
            os.symlink(d, self.root + "/sys/class/apex/apex_0/device")
            write(self.root + "/dev/apex_0")


class FindTest(unittest.TestCase):
    def setUp(self):
        self.box = Box()
        self.addCleanup(shutil.rmtree, self.box.root)

    def scan(self, pack="/nonexistent"):
        return {d.kind: d for d in hardware.scan(self.box.root, pack)}

    def test_cpu_is_always_there(self):
        found = self.scan()
        self.assertEqual(list(found), ["cpu"])
        self.assertEqual(found["cpu"].name, "Fake CPU")

    def test_usb_coral_before_and_after_its_firmware(self):
        self.box.usb()
        first = self.scan()["coral_usb"]
        self.box.usb(product="9302", num="6")
        second = self.scan()["coral_usb"]
        self.assertEqual((first.key, first.problem, second.problem), (second.key, None, None))
        self.assertNotEqual(first.signature, second.signature)

    @unittest.skipIf(os.getuid() == 0, "root may open everything")
    def test_usb_coral_without_the_udev_rule(self):
        self.box.usb(access=False)
        self.assertTrue(self.scan()["coral_usb"].problem.startswith("no_access:"))

    def test_pcie_coral(self):
        self.box.coral_pcie(driver=False)
        self.assertTrue(self.scan()["coral_pcie"].problem.startswith("no_driver:"))
        shutil.rmtree(self.box.root + "/sys/bus/pci")
        self.box.coral_pcie()
        self.assertIsNone(self.scan()["coral_pcie"].problem)

    def test_nvidia(self):
        d = self.box.pci("0000:01:00.0", "0x10de", "0x2489", "0x030000", "nouveau")
        self.assertIn("nouveau", self.scan()["nvidia"].problem)
        os.unlink(d + "/driver")
        os.makedirs(self.box.root + "/drivers/nvidia")
        os.symlink(self.box.root + "/drivers/nvidia", d + "/driver")
        write(self.box.root + "/dev/nvidiactl")
        write(self.box.root + "/proc/driver/nvidia/gpus/0000:01:00.0/information",
              "Model: \t\t Fake RTX\n")
        self.assertTrue(self.scan()["nvidia"].problem.startswith("no_runtime:"))
        found = self.scan(pack=self.box.root)["nvidia"]
        self.assertEqual((found.name, found.problem), ("Fake RTX", None))

    def test_intel_gpu_and_npu(self):
        gpu = self.box.pci("0000:00:02.0", "0x8086", "0x46d1", "0x030000", "i915")
        npu = self.box.pci("0000:00:0b.0", "0x8086", "0x7d1d", "0x120000", "intel_vpu")
        self.assertTrue(self.scan()["openvino_gpu"].problem.startswith("no_driver:"))
        os.makedirs(gpu + "/drm/renderD128")
        os.makedirs(npu + "/accel/accel0")
        self.assertTrue(self.scan()["openvino_gpu"].problem.startswith("no_runtime:"))
        write(self.box.root + "/etc/OpenCL/vendors/intel.icd")
        write(self.box.root + "/usr/lib/x86_64-linux-gnu/libze_intel_npu.so.1")
        write(self.box.root + "/dev/dri/renderD128")
        write(self.box.root + "/dev/accel/accel0")
        found = self.scan()
        self.assertIsNone(found["openvino_gpu"].problem)
        self.assertIsNone(found["openvino_npu"].problem)

    def test_a_wanted_model_that_does_not_fit_is_skipped(self):
        self.assertEqual(models.candidates("cpu", "mobiledet-320"), models.DEFAULTS["cpu"])
        self.assertEqual(models.candidates("cpu", "dfine-s-640")[0], "dfine-s-640")
        self.assertEqual(models.candidates("coral_usb", "nonsense"), ["mobiledet-320"])


class Client:
    def __init__(self, path):
        self.socket = socket.socket(socket.AF_UNIX)
        self.socket.settimeout(30)
        try:
            self.socket.connect(path)
        except OSError:
            self.socket.close()
            raise
        self.file = self.socket.makefile("rwb")
        self.status = self.read()

    def read(self):
        line = self.file.readline()
        return json.loads(line) if line else None

    def close(self):
        self.file.close()
        self.socket.close()

    def ask(self, number, first=0, size=None):
        width, height = size or (self.status["width"], self.status["height"])
        self.file.write(json.dumps({"id": number, "width": width, "height": height}).encode()
                        + b"\n" + bytes([first]) * (width * height * 3))
        self.file.flush()

    def configure(self, **settings):
        self.file.write(json.dumps({"configure": settings}).encode() + b"\n")
        self.file.flush()

    def answer(self):
        while True:
            message = self.read()
            if message is None or "detectors" not in message:
                return message
            self.status = message

    def until(self, active, seconds=20):
        """Reads until this kind is in use."""
        end = time.monotonic() + seconds
        while self.status["active"] != active:
            if time.monotonic() > end:
                raise AssertionError(f"{active} is not active: {self.status}")
            self.status = self.read()
        return self.status

    def detector(self, kind):
        return next(d for d in self.status["detectors"] if d["kind"] == kind)


class ServerCase(unittest.TestCase):
    def start(self, **env):
        self.box = Box()
        self.addCleanup(shutil.rmtree, self.box.root)
        self.how = os.path.join(self.box.root, "how")
        os.makedirs(self.how)
        self.path = os.path.join(self.box.root, "s")
        self.env = {**os.environ, "JIRIS_DETECT_SOCKET": self.path, "PYTHONPATH": DETECTOR,
                    "JIRIS_DETECT_ROOT": self.box.root, "FAKE_ENGINES": self.how,
                    "JIRIS_DETECT_ENGINES": os.path.join(REPO, "tests", "fake_engines.py"), **env}

    def run_server(self):
        log = open(os.path.join(self.box.root, "log"), "w+", encoding="utf-8")
        self.addCleanup(log.close)
        self.server = subprocess.Popen([sys.executable, "-B", "-m", "jiris_detect"], env=self.env,
                                       stderr=log, stdout=log)
        self.addCleanup(self.server.wait)
        self.addCleanup(self.server.terminate)
        return self.first_connect()

    def first_connect(self):
        end = time.monotonic() + 10
        while True:
            try:
                return self.connect()
            except (FileNotFoundError, ConnectionRefusedError):  # the file is there a moment before it listens
                self.assertIsNone(self.server.poll())
                self.assertLess(time.monotonic(), end)
                time.sleep(0.02)

    def connect(self):
        client = Client(self.path)
        self.addCleanup(client.close)
        return client


class ServerTest(ServerCase):
    def test_status_and_answers(self):
        self.start()
        client = self.run_server()
        self.assertEqual(client.status["active"], "cpu")
        self.assertEqual((client.status["width"], client.status["model"]), (640, "dfine-n-640"))
        self.assertEqual(client.status["labels"][0], "person")
        self.assertEqual(client.detector("cpu")["state"], "ready")
        self.assertEqual(os.stat(self.path).st_mode & 0o777, 0o660)
        for i in range(8):  # all before the first answer
            client.ask(i, first=i * 10)
        for i in range(8):
            answer = client.answer()
            self.assertEqual((answer["id"], answer["boxes"][0]["score"]), (i, i * 10 / 255))
            self.assertIn("ms", answer)

    def test_more_pictures_than_allowed_wait(self):
        self.start()
        client = self.run_server()
        client.ask("warm")
        client.answer()
        import threading
        sender = threading.Thread(target=lambda: [client.ask(i) for i in range(30)])
        sender.start()
        self.assertEqual([client.answer()["id"] for _ in range(30)], list(range(30)))
        sender.join()

    def test_bad_input_closes_only_that_connection(self):
        self.start()
        good = self.run_server()
        for bad in (b"nonsense\n", b"[]\n", b'{"id":1,"width":5000,"height":5000}\n',
                    b'{"id":1,"width":-1,"height":320}\n', b'{"id":1}\n', b"x" * 200000,
                    b'{"width":320,"height":320}\n', b'{"configure":{"order":"cpu"}}\n',
                    b'{"configure":7}\n', b'{"id":1,"width":true,"height":320}\n', b"\xff\xfe\n"):
            with self.subTest(bad[:40]):
                client = self.connect()
                try:
                    client.file.write(bad)
                    client.file.flush()
                    while (line := client.read()) is not None:
                        self.assertIn("detectors", line)
                except ConnectionError:
                    pass
        half = self.connect()  # leaves in the middle of a picture
        half.file.write(b'{"id":1,"width":320,"height":320}\nabc')
        half.close()
        good.ask(1, 51)
        self.assertEqual(good.answer()["boxes"][0]["score"], 0.2)

    def test_coral_unplugged_and_back(self):
        self.start()
        self.box.usb(product="9302")
        client = self.run_server()
        client.until("coral_usb")
        self.assertEqual((client.status["width"], client.status["model"]), (320, "mobiledet-320"))
        self.assertEqual(client.detector("cpu")["state"], "unused")
        self.box.usb(plugged=False)
        start = time.monotonic()
        client.until("cpu")
        self.assertLess(time.monotonic() - start, 10)
        self.assertEqual([d["kind"] for d in client.status["detectors"]], ["cpu"])
        client.ask(1, size=(320, 320))  # the size from before the change still works
        self.assertEqual(client.answer()["id"], 1)
        self.box.usb()
        client.until("coral_usb")
        self.assertEqual(client.detector("coral_usb")["id"], "coral_usb:0")

    def test_crash_of_a_driver(self):
        self.start()
        self.box.usb()
        write(self.how + "/coral_usb", "crash")
        client = self.run_server()
        client.until("coral_usb")
        for i in range(8):
            client.ask(i, i)
        for i in range(8):  # no picture is lost
            answer = client.answer()
            self.assertEqual((answer["id"], answer["boxes"][0]["score"]), (i, i / 255))
        client.until("cpu")
        self.assertEqual(client.detector("coral_usb")["state"], "failed")
        self.assertEqual(client.detector("coral_usb")["problem"], "crashed: SIGSEGV")

    def test_driver_that_hangs(self):
        self.start()
        self.box.usb()
        write(self.how + "/coral_usb", "hang")
        client = self.run_server()
        client.until("coral_usb")
        client.ask(1, 255)
        self.assertEqual(client.answer()["boxes"][0]["score"], 1.0)
        client.until("cpu")
        self.assertTrue(client.detector("coral_usb")["problem"].startswith("timeout:"))

    def test_order_and_a_detector_that_does_not_load(self):
        self.start()
        self.box.coral_pcie()
        self.box.usb()
        write(self.how + "/coral_pcie", "fail")
        client = self.run_server()
        client.until("coral_usb")
        self.assertEqual(client.detector("coral_pcie")["state"], "failed")
        self.assertIn("does not load", client.detector("coral_pcie")["problem"])
        client.configure(order=["cpu", "coral_usb"], model=None)
        client.until("cpu")
        client.configure(order=["coral_usb"], model="efficientdet-lite1-384")
        client.until("coral_usb")
        self.assertEqual(client.status["width"], 384)
        client.configure(order=["coral_usb"], model=None)
        while client.status["model"] != "mobiledet-320":
            client.status = client.read()
        client.configure(order=["cpu"], model="")
        client.until("cpu")
        client.configure(order=None, model=None)  # no wish: the usual order
        client.until("coral_usb")

    def test_coral_without_driver(self):
        self.start()
        self.box.coral_pcie(driver=False)
        client = self.run_server()
        client.until("cpu")
        self.assertEqual(client.detector("coral_pcie")["state"], "missing_driver")

    def test_cpu_helps_out_while_another_one_starts(self):
        self.start()
        self.box.usb()
        write(self.how + "/coral_usb", "slow")
        # The limit is 5 s in real life. This program sets it lower and runs the server.
        run = "from jiris_detect import server as s; s.STOPGAP_AFTER = 0.5; s.LOOK_EVERY = 0.2; s.main()"
        self.server = subprocess.Popen([sys.executable, "-B", "-c", run], env=self.env,
                                       stderr=subprocess.DEVNULL)
        self.addCleanup(self.server.wait)
        self.addCleanup(self.server.terminate)
        client = self.first_connect()
        self.assertEqual(client.status["active"], "cpu")
        client.until("coral_usb")

    def test_worker_ends_with_the_server(self):
        self.start()
        self.run_server()
        workers = subprocess.run(["pgrep", "-P", str(self.server.pid)], capture_output=True,
                                 text=True, check=True).stdout.split()
        self.assertEqual(len(workers), 1)
        self.server.kill()
        self.server.wait()
        end = time.monotonic() + 5
        while os.path.exists(f"/proc/{workers[0]}"):
            self.assertLess(time.monotonic(), end)
            time.sleep(0.05)


class PackTest(unittest.TestCase):
    def test_every_download_is_pinned(self):
        for pin in pack.pins()["bundle"] + pack.pins()["nvidia"]:
            self.assertRegex(pin["sha256"], "^[0-9a-f]{64}$")
            self.assertTrue(pin["url"].startswith("https://"), pin["url"])
            for moving in ("/main/", "/master/", "/latest/"):
                self.assertNotIn(moving, pin["url"])
            self.assertTrue(pin["license"])
        for pin in pack.pins()["bundle"]:
            self.assertIn(pin["license"], ("Apache-2.0", "MIT", "BSD-3-Clause"))
            with open(REPO + "/LICENSES/detector.md", encoding="utf-8") as f:
                self.assertIn(pin["sha256"], f.read(), pin["name"])

    def test_wrong_hash_is_refused(self):
        with tempfile.TemporaryDirectory() as d:
            write(d + "/x", "not the model")
            with self.assertRaises(SystemExit):
                pack.download({"url": f"file://{d}/x", "sha256": "0" * 64}, d + "/downloads")
            self.assertEqual(os.listdir(d + "/downloads"), [])


@unittest.skipUnless(HAS_BUNDLE, "run detector/build first, with Python 3.14")
class RealTest(ServerCase):
    """Real libraries and models, from the bundle."""

    def engines(self, code, **env):
        """Runs code in a process of its own, because a library can crash."""
        start = (f"import sys; sys.path[:0] = [{BUNDLE + '/site'!r}, {DETECTOR!r}]; B = {BUNDLE!r}\n"
                 "from jiris_detect import engines, models; import numpy as np\n"
                 "def load(kind, name): return engines.load(dict(kind=kind, key='', name=kind, "
                 "bundle=B, pack=''), models.MODELS[name])\n")
        return subprocess.run([sys.executable, "-I", "-B", "-c", start + code], text=True,
                              env={**os.environ, **env}, capture_output=True, timeout=60)

    def test_cpu_with_the_real_model(self):
        self.start()
        del self.env["JIRIS_DETECT_ENGINES"]
        self.env["JIRIS_DETECT_BUNDLE"] = BUNDLE
        client = self.run_server()
        self.assertEqual(client.status["active"], "cpu")
        client.ask(1, first=114)
        for box in client.answer()["boxes"]:  # a gray picture. Weak guesses are normal.
            self.assertLess(box["score"], 0.5)

    def test_real_libedgetpu_without_a_coral(self):
        done = self.engines("load('coral_usb', 'mobiledet-320')")
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn("libedgetpu cannot open the Coral", done.stderr)

    def test_coral_models_are_compiled_for_the_edge_tpu(self):
        done = self.engines(
            "from ai_edge_litert.interpreter import Interpreter\n"
            "for m in models.MODELS.values():\n"
            "    if m.kinds == models.CORAL:\n"
            "        i = Interpreter(B + '/models/' + m.file); d = i.get_input_details()[0]\n"
            "        print(i._get_ops_details()[0]['op_name'], d['dtype'].__name__, "
            "list(map(int, d['shape'])) == [1, m.size, m.size, 3])\n")
        self.assertEqual(done.stdout.splitlines(), ["edgetpu-custom-op uint8 True"] * 2, done.stderr)

    def test_coral_path_with_a_fake_library(self):
        with tempfile.TemporaryDirectory() as d:
            library = self.fake_library(d)
            for name in ("mobiledet-320", "efficientdet-lite1-384"):
                code = (f"e = load('coral_usb', {name!r}); n = e.size\n"
                        "print({b['label'] for b in e.infer(bytes(n * n * 3), n, n)})")
                done = self.engines(code, JIRIS_DETECT_EDGETPU=library)
                self.assertEqual(done.stdout.strip(), "{'person'}", done.stderr)
            # The whole server: the Coral dies like an unplugged one, and the CPU takes over.
            for how, problem in (("fail", "device_error:"), ("abort", "crashed: SIGABRT")):
                with self.subTest(how):
                    self.start(JIRIS_DETECT_EDGETPU=library, JIRIS_DETECT_BUNDLE=BUNDLE,
                               FAKE_EDGETPU=how, FAKE_EDGETPU_AFTER="9")
                    del self.env["JIRIS_DETECT_ENGINES"]
                    self.box.usb(product="9302")
                    client = self.run_server()
                    client.until("coral_usb")
                    for i in range(5):
                        client.ask(i, size=(320, 320))
                        self.assertIn("boxes", client.answer())
                    client.until("cpu")
                    self.assertTrue(client.detector("coral_usb")["problem"].startswith(problem),
                                    client.status)

    def fake_library(self, folder):
        if not shutil.which("gcc"):
            self.skipTest("needs gcc")
        for name, sha256 in (
                ("tensorflow/lite/core/c/common.h", "21ac2ebaeb10d96248509f15aaa15b9488b206b5ba2658dda94ad8b1c235e967"),
                ("tensorflow/lite/core/c/c_api_types.h", "25b8817967aa0249e7f07f7b2296d8be500d057b1220e17072aac5e6df55d57a"),
                ("tensorflow/lite/core/async/c/types.h", "09caaccd1a1ebb824d9748fc36a5e0c3d45f9c99f3f0f80ce2cca87218687d14"),
                ("tensorflow/compiler/mlir/lite/core/c/tflite_types.h", "11b64f1ec5e013e39953ffdae21a6cc139ba1ca500a302ebfff76df2681ea4b7")):
            try:
                got = pack.download({"url": HEADERS + name, "sha256": sha256},
                                    os.path.expanduser("~/.cache/jiris-detector/downloads"))
            except OSError as e:
                self.skipTest(f"cannot fetch {name}: {e}")
            os.makedirs(os.path.dirname(os.path.join(folder, name)), exist_ok=True)
            shutil.copyfile(got, os.path.join(folder, name))
        library = os.path.join(folder, "fake.so")
        subprocess.run(["gcc", "-shared", "-fPIC", "-I", folder, "-o", library,
                        os.path.join(REPO, "tests", "fake_edgetpu.c")], check=True)
        return library

    def test_boxes(self):
        """Known numbers through the decoders: top-left corner, size, best class, one per thing."""
        done = self.engines(
            "logits = np.full((300, 80), -9.0); boxes = np.zeros((300, 4)) + .1\n"
            "logits[5, 2] = 3; logits[5, 7] = 2; boxes[5] = [.5, .5, .2, .4]\n"   # car, or truck
            "logits[6, 7] = 1; boxes[6] = [.5, .5, .21, .4]\n"                   # truck on the same car
            "logits[7, 4] = 9; boxes[7] = [.2, .2, .1, .1]\n"                    # an airplane
            "logits[8, 0] = 2; boxes[8] = [1, .5, .2, .2]\n"                     # over the edge
            "logits[9, 0] = 1.5; boxes[9] = [.5, .5, .2, .4]\n"                  # person overlapping car stays
            "import json; print(json.dumps(engines.dfine(logits, boxes)))\n"
            "print(engines.resize(np.full((416, 416, 3), 7, np.uint8), 640).shape)\n")
        lines = done.stdout.splitlines()
        self.assertEqual(json.loads(lines[0]), [
            {"label": "car", "score": 0.953, "box": [0.4, 0.3, 0.2, 0.4]},
            {"label": "person", "score": 0.881, "box": [0.9, 0.4, 0.1, 0.2]},
            {"label": "person", "score": 0.818, "box": [0.4, 0.3, 0.2, 0.4]}], done.stderr)
        self.assertEqual(lines[1], "(640, 640, 3)")


if __name__ == "__main__":
    unittest.main()
