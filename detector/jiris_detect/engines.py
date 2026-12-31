"""Runs a model on real hardware. Only the worker imports this, never the server."""
import ctypes
import glob
import os

import numpy as np

from jiris_detect.models import COCO80, COCO90, LABELS, MIN_SCORE


def threads():
    """Half of the cores, at most 4: recording and live video need the rest."""
    return max(1, min(4, len(os.sched_getaffinity(0)) // 2))


def resize(picture, size):
    """Bilinear. Only for pictures that were sent just before another detector took over."""
    h, w = picture.shape[:2]
    if (h, w) == (size, size):
        return picture

    def axis(n):
        at = np.clip((np.arange(size) + 0.5) * n / size - 0.5, 0, n - 1)
        low = at.astype(np.int32)
        return low, np.minimum(low + 1, n - 1), (at - low).astype(np.float32)
    y0, y1, fy = axis(h)
    x0, x1, fx = axis(w)
    fx, fy = fx[None, :, None], fy[:, None, None]
    top = picture[y0][:, x0] * (1 - fx) + picture[y0][:, x1] * fx
    low = picture[y1][:, x0] * (1 - fx) + picture[y1][:, x1] * fx
    return (top * (1 - fy) + low * fy + 0.5).astype(np.uint8)


def finish(labels, scores, boxes, overlap=0.7):
    """Boxes for the answer. `boxes` are x, y, w, h. Drops a weaker box on the same thing."""
    if not (np.isfinite(scores).all() and np.isfinite(boxes).all()):
        raise RuntimeError("the detector gave broken numbers")
    order = [i for i in np.argsort(-scores) if scores[i] >= MIN_SCORE][:100]
    x0, y0 = np.clip(boxes[:, 0], 0, 1), np.clip(boxes[:, 1], 0, 1)
    x1 = np.clip(boxes[:, 0] + boxes[:, 2], 0, 1)
    y1 = np.clip(boxes[:, 1] + boxes[:, 3], 0, 1)
    area = (x1 - x0) * (y1 - y0)
    kept = []
    for i in order:
        if area[i] <= 0:
            continue
        for j in kept:
            both = (max(0.0, min(x1[i], x1[j]) - max(x0[i], x0[j]))
                    * max(0.0, min(y1[i], y1[j]) - max(y0[i], y0[j])))
            if both > overlap * (area[i] + area[j] - both):
                break
        else:
            kept.append(i)
    return [{"label": LABELS[labels[i]], "score": round(float(scores[i]), 3),
             "box": [round(float(v), 4) for v in (x0[i], y0[i], x1[i] - x0[i], y1[i] - y0[i])]}
            for i in kept]


def dfine(logits, boxes):
    """300 guesses of D-FINE: a score for each of 80 classes, and the middle and size of a box."""
    logits = logits[:, COCO80].astype(np.float32)
    best = logits.argmax(1)
    scores = 1 / (1 + np.exp(-logits[np.arange(len(best)), best]))
    boxes = boxes.astype(np.float32)
    return finish(best, scores, np.concatenate([boxes[:, :2] - boxes[:, 2:] / 2, boxes[:, 2:]], 1))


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
        core = ov.Core()
        device = {"cpu": "CPU", "openvino_gpu": "GPU", "openvino_npu": "NPU"}[job["kind"]]
        options = {"PERFORMANCE_HINT": "LATENCY"}
        if device == "CPU":
            options.update(INFERENCE_NUM_THREADS=threads(), NUM_STREAMS=1)
        elif job.get("cache"):
            options["CACHE_DIR"] = job["cache"]  # the first start on a GPU compiles for long
        if device == "GPU":
            names = [d for d in core.available_devices if d.startswith("GPU")]
            # With a second graphics chip there is GPU.0 and GPU.1. Take the one of this slot.
            for name in names:
                if job["key"] in str(self._property(core, name, "DEVICE_PCI_INFO")):
                    device = name
        net = core.read_model(path)
        net.reshape([1, 3, model.size, model.size])
        steps = PrePostProcessor(net)
        steps.input().tensor().set_element_type(ov.Type.u8).set_layout(ov.Layout("NHWC"))
        steps.input().model().set_layout(ov.Layout("NCHW"))
        steps.input().preprocess().convert_element_type(ov.Type.f32).scale(255.0)
        compiled = core.compile_model(steps.build(), device, options)
        self.request = compiled.create_infer_request()
        self.outputs = [compiled.output("logits"), compiled.output("pred_boxes")]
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
        logits, boxes = (self.request.get_tensor(o).data[0] for o in self.outputs)
        return dfine(logits, boxes)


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
        self.input = self.net.get_input_details()[0]["index"]
        # boxes, classes, scores, count
        self.outputs = [o["index"] for o in self.net.get_output_details()]
        self.size = model.size
        self.name = "Coral USB Accelerator" if device == "usb" else "Coral PCIe Accelerator"

    def run(self, picture):
        self.net.set_tensor(self.input, picture[None])
        self.net.invoke()
        boxes, classes, scores, _ = (self.net.get_tensor(o)[0] for o in self.outputs)
        return coral(boxes, classes, scores)


def coral(boxes, classes, scores):
    """Answer of TFLite_Detection_PostProcess: boxes are top, left, bottom, right."""
    known = {c: i for i, c in enumerate(COCO90)}
    use = [i for i, c in enumerate(classes) if int(c) in known]
    boxes = boxes[use]
    return finish([known[int(classes[i])] for i in use], scores[use],
                  np.stack([boxes[:, 1], boxes[:, 0], boxes[:, 3] - boxes[:, 1],
                            boxes[:, 2] - boxes[:, 0]], 1))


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
        options.log_severity_level = 3
        self.net = ort.InferenceSession(path, options, providers=[
            ("CUDAExecutionProvider", {"cudnn_conv_algo_search": "HEURISTIC"}),
            "CPUExecutionProvider"])
        # Without a working GPU, ONNX Runtime quietly takes the CPU.
        if self.net.get_providers()[0] != "CUDAExecutionProvider":
            raise RuntimeError("CUDA does not start")
        self.size = model.size
        self.name = job["name"]

    def run(self, picture):
        x = (picture.transpose(2, 0, 1)[None] / np.float32(255)).astype(np.float32)
        logits, boxes = self.net.run(["logits", "pred_boxes"], {"pixel_values": x})
        return dfine(logits[0], boxes[0])


def load(job, model):
    path = os.path.join(job["bundle"], "models", model.file)
    if job["kind"] in ("coral_usb", "coral_pcie"):
        return Coral(job, model, path)
    return (Nvidia if job["kind"] == "nvidia" else OpenVino)(job, model, path)
