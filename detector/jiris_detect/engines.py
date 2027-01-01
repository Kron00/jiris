"""Runs a model on real hardware. Only the worker imports this, never the server."""
import ctypes
import glob
import math
import os

import numpy as np

from jiris_detect.models import COCO80, COCO90, LABELS, MIN_SCORE

_COCO80 = np.array(COCO80, dtype=np.intp)
_MIN_LOGIT = math.log(MIN_SCORE / (1.0 - MIN_SCORE))
_COCO90_LUT = np.full(max(COCO90) + 1, -1, dtype=np.int32)
for _idx, _coco in enumerate(COCO90):
    _COCO90_LUT[_coco] = _idx
# Vehicle labels that detectors often swap on the same object share one NMS group;
# distinct classes like person and bicycle/car do not suppress each other.
_GROUP = [2 if name in ("car", "truck", "bus") else i for i, name in enumerate(LABELS)]


def threads():
    """Half of the cores, at most 4: recording and live video need the rest."""
    return max(1, min(4, len(os.sched_getaffinity(0)) // 2))


def resize(picture, size):
    """Bilinear. Only for pictures that were sent just before another detector took over."""
    h, w = picture.shape[:2]
    if (h, w) == (size, size):
        return picture

    def axis(n):
        at = np.clip((np.arange(size, dtype=np.float32) + 0.5) * (n / size) - 0.5, 0.0, n - 1.0)
        low = at.astype(np.int32)
        w1 = np.rint((at - low) * 256.0).astype(np.uint16)
        return low, np.minimum(low + 1, n - 1), 256 - w1, w1

    y0, y1, wy0, wy1 = axis(h)
    x0, x1, wx0, wx1 = axis(w)
    if h * size < size * w:
        tmp = (picture[:, x0].astype(np.uint16) * wx0[:, None]
               + picture[:, x1].astype(np.uint16) * wx1[:, None] + 128) >> 8
        out = (tmp[y0] * wy0[:, None, None] + tmp[y1] * wy1[:, None, None] + 128) >> 8
    else:
        tmp = (picture[y0].astype(np.uint16) * wy0[:, None, None]
               + picture[y1].astype(np.uint16) * wy1[:, None, None] + 128) >> 8
        out = (tmp[:, x0] * wx0[:, None] + tmp[:, x1] * wx1[:, None] + 128) >> 8
    return out.astype(np.uint8)


def finish(labels, scores, boxes, overlap=0.7):
    """Boxes for the answer. `boxes` are x, y, w, h. Drops a weaker box on the same thing."""
    if not (np.isfinite(scores).all() and np.isfinite(boxes).all()):
        raise RuntimeError("the detector gave broken numbers")
    keep = np.flatnonzero(scores >= MIN_SCORE)
    if len(keep) == 0:
        return []
    order = keep[np.argsort(-scores[keep])[:100]]
    b = boxes[order]
    x0 = np.clip(b[:, 0], 0.0, 1.0)
    y0 = np.clip(b[:, 1], 0.0, 1.0)
    x1 = np.clip(b[:, 0] + b[:, 2], 0.0, 1.0)
    y1 = np.clip(b[:, 1] + b[:, 3], 0.0, 1.0)
    area = (x1 - x0) * (y1 - y0)
    x0l, y0l, x1l, y1l, areal = x0.tolist(), y0.tolist(), x1.tolist(), y1.tolist(), area.tolist()
    lbls = [int(labels[i]) for i in order]
    scrs = scores[order].tolist()
    kept = []
    out = []
    for k in range(len(order)):
        ak = areal[k]
        if ak <= 0.0:
            continue
        kx0, ky0, kx1, ky1 = x0l[k], y0l[k], x1l[k], y1l[k]
        gk = _GROUP[lbls[k]]
        for j in kept:
            if _GROUP[lbls[j]] != gk:
                continue
            iw = min(kx1, x1l[j]) - max(kx0, x0l[j])
            if iw <= 0.0:
                continue
            ih = min(ky1, y1l[j]) - max(ky0, y0l[j])
            if ih <= 0.0:
                continue
            both = iw * ih
            if both > overlap * (ak + areal[j] - both):
                break
        else:
            kept.append(k)
            out.append({
                "label": LABELS[lbls[k]],
                "score": round(scrs[k], 3),
                "box": [round(kx0, 4), round(ky0, 4), round(kx1 - kx0, 4), round(ky1 - ky0, 4)],
            })
    return out


def dfine(logits, boxes):
    """300 guesses of D-FINE: a score for each of 80 classes, and the middle and size of a box."""
    sub = logits[:, _COCO80]
    if not (np.isfinite(sub).all() and np.isfinite(boxes).all()):
        raise RuntimeError("the detector gave broken numbers")
    best = sub.argmax(1)
    top = sub[np.arange(len(best)), best]
    keep = np.flatnonzero(top >= _MIN_LOGIT)
    if len(keep) == 0:
        return []
    scores = 1.0 / (1.0 + np.exp(-top[keep].astype(np.float32)))
    b = boxes[keep].astype(np.float32)
    xywh = np.empty_like(b)
    xywh[:, :2] = b[:, :2] - b[:, 2:] * 0.5
    xywh[:, 2:] = b[:, 2:]
    return finish(best[keep], scores, xywh)


class Engine:
    size = 0
    name = ""

    def infer(self, data, width, height):
        picture = np.frombuffer(data, np.uint8).reshape(height, width, 3)
        return self.run(resize(picture, self.size))


class OpenVino(Engine):
    """CPU, Intel graphics and Intel NPU."""

    def __init__(self, job, model, path):
        import openvino as ov
        from openvino.preprocess import PrePostProcessor
        self._ov = ov
        core = ov.Core()
        # With two Intel graphics chips, "GPU" is the first one.
        device = {"cpu": "CPU", "openvino_gpu": "GPU", "openvino_npu": "NPU"}[job["kind"]]
        options = {"PERFORMANCE_HINT": "LATENCY"}
        if device == "CPU":
            options.update(INFERENCE_NUM_THREADS=threads(), NUM_STREAMS=1)
        elif job.get("cache"):
            options["CACHE_DIR"] = job["cache"]  # the first start on a GPU compiles for long
        net = core.read_model(path)
        net.reshape([1, 3, model.size, model.size])
        steps = PrePostProcessor(net)
        steps.input().tensor().set_element_type(ov.Type.u8).set_layout(ov.Layout("NHWC"))
        steps.input().model().set_layout(ov.Layout("NCHW"))
        steps.input().preprocess().convert_element_type(ov.Type.f32).scale(255.0)
        compiled = core.compile_model(steps.build(), device, options)
        self.request = compiled.create_infer_request()
        self._logits = self.request.get_tensor(compiled.output("logits"))
        self._boxes = self.request.get_tensor(compiled.output("pred_boxes"))
        self.size = model.size
        self.name = " ".join(str(self._property(core, device, "FULL_DEVICE_NAME") or device).split())

    @staticmethod
    def _property(core, device, name):
        try:
            return core.get_property(device, name)
        except Exception:  # noqa: BLE001 - not every device has every property
            return None

    def run(self, picture):
        self.request.infer({0: picture[None]}, share_inputs=True)
        return dfine(self._logits.data[0], self._boxes.data[0])


class Coral(Engine):
    """USB and PCIe Coral, with an int8 model that was compiled for the Edge TPU."""

    def __init__(self, job, model, path):
        from ai_edge_litert.interpreter import Interpreter, load_delegate
        library = os.environ.get("JIRIS_DETECT_EDGETPU") or os.path.join(
            job["bundle"], "lib", "libedgetpu.so.1")
        # The library has an own order for several Corals, so with two it can take the other one.
        device = "usb" if job["kind"] == "coral_usb" else "pci"
        try:
            delegate = load_delegate(library, {"device": device})
        except ValueError as e:
            raise RuntimeError(f"libedgetpu cannot open the Coral ({e})") from e
        self.net = Interpreter(path, experimental_delegates=[delegate], num_threads=1)
        self.net.allocate_tensors()
        self._input = self.net.tensor(self.net.get_input_details()[0]["index"])
        # boxes, classes, scores, count
        self._outputs = [self.net.tensor(o["index"]) for o in self.net.get_output_details()]
        self.size = model.size
        self.name = "Coral USB Accelerator" if device == "usb" else "Coral PCIe Accelerator"

    def run(self, picture):
        self._input()[0] = picture
        self.net.invoke()
        # Drop views into LiteRT internal buffers before returning so the next invoke() stays safe.
        boxes, classes, scores = self._outputs[0]()[0], self._outputs[1]()[0], self._outputs[2]()[0]
        try:
            return coral(boxes, classes, scores)
        finally:
            del boxes, classes, scores


def coral(boxes, classes, scores):
    """Answer of TFLite_Detection_PostProcess: boxes are top, left, bottom, right."""
    if not (np.isfinite(scores).all() and np.isfinite(boxes).all()):
        raise RuntimeError("the detector gave broken numbers")
    cls = classes.astype(np.int32)
    valid = (scores >= MIN_SCORE) & (cls >= 0) & (cls < len(_COCO90_LUT))
    if not valid.any():
        return []
    idx = np.flatnonzero(valid)
    mapped = _COCO90_LUT[cls[idx]]
    ok = mapped >= 0
    if not ok.any():
        return []
    idx = idx[ok]
    b = boxes[idx]
    xywh = np.empty((len(idx), 4), dtype=np.float32)
    xywh[:, 0] = b[:, 1]
    xywh[:, 1] = b[:, 0]
    xywh[:, 2] = b[:, 3] - b[:, 1]
    xywh[:, 3] = b[:, 2] - b[:, 0]
    return finish(mapped[ok], scores[idx], xywh)


class Nvidia(Engine):
    """ONNX Runtime with CUDA, from the optional package."""

    def __init__(self, job, model, path):
        import sys
        site = os.path.join(job["pack"], "site")
        sys.path.insert(0, site)
        # Python has no search path for libraries in other packages, so load them in this order.
        for pattern in ("cuda_runtime/lib64/libcudart.so.*", "cublas/lib64/libcublasLt.so.*",
                        "cublas/lib64/libcublas.so.*", "curand/lib64/libcurand.so.*",
                        "cu13/lib/libcudart.so.*", "cu13/lib/libcublasLt.so.*",
                        "cu13/lib/libcublas.so.*", "cu13/lib/libcurand.so.*",
                        "cudnn/lib/libcudnn*.so.*"):
            for library in sorted(glob.glob(os.path.join(site, "nvidia", pattern))):
                ctypes.CDLL(library, ctypes.RTLD_GLOBAL)
        import onnxruntime as ort
        options = ort.SessionOptions()
        options.intra_op_num_threads = 1
        options.graph_optimization_level = ort.GraphOptimizationLevel.ORT_ENABLE_ALL
        options.log_severity_level = 3
        self.net = ort.InferenceSession(path, options, providers=[
            ("CUDAExecutionProvider", {"cudnn_conv_algo_search": "HEURISTIC"}),
            "CPUExecutionProvider"])
        # Without a working GPU, ONNX Runtime quietly takes the CPU.
        if self.net.get_providers()[0] != "CUDAExecutionProvider":
            raise RuntimeError("CUDA does not start")
        self.size = model.size
        self.name = job["name"]
        self._buf = np.empty((1, 3, model.size, model.size), dtype=np.float32)
        self._lut = np.arange(256, dtype=np.float32) * np.float32(1.0 / 255.0)

    def run(self, picture):
        np.take(self._lut, picture.transpose(2, 0, 1), out=self._buf[0])
        logits, boxes = self.net.run(["logits", "pred_boxes"], {"pixel_values": self._buf})
        return dfine(logits[0], boxes[0])


def load(job, model):
    path = os.path.join(job["bundle"], "models", model.file)
    if job["kind"] in ("coral_usb", "coral_pcie"):
        return Coral(job, model, path)
    return (Nvidia if job["kind"] == "nvidia" else OpenVino)(job, model, path)
