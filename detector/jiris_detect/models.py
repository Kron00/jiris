"""The models, and which one each kind of detector uses."""
from dataclasses import dataclass

# The names of COCO that matter at a house, in the order of the status line.
LABELS = ["person", "bicycle", "car", "motorcycle", "bus", "truck", "bird", "cat", "dog",
          "horse", "sheep", "cow", "bear"]
# Place of each label in the 80 classes that D-FINE knows, and in the 90 of the Coral models.
COCO80 = [0, 1, 2, 3, 5, 7, 14, 15, 16, 17, 18, 19, 21]
COCO90 = [0, 1, 2, 3, 5, 7, 15, 16, 17, 18, 19, 20, 22]

# Kinds of detectors, best first. This is the order until the recorder sends another one.
ORDER = ["coral_pcie", "coral_usb", "nvidia", "openvino_gpu", "openvino_npu", "cpu"]
CORAL = ("coral_pcie", "coral_usb")
OTHERS = ("nvidia", "openvino_gpu", "openvino_npu", "cpu")

# Weaker boxes are not sent. The lowest setting in the API is 0.1.
MIN_SCORE = 0.1


@dataclass(frozen=True)
class Model:
    file: str
    size: int
    kinds: tuple


MODELS = {
    "mobiledet-320": Model("ssdlite_mobiledet_coco_qat_postprocess_edgetpu.tflite", 320, CORAL),
    "efficientdet-lite1-384": Model("efficientdet_lite1_384_ptq_edgetpu.tflite", 384, CORAL),
    "dfine-s-640": Model("dfine_s_coco.onnx", 640, OTHERS),
    "dfine-n-640": Model("dfine_n_coco.onnx", 640, OTHERS),
    "dfine-n-416": Model("dfine_n_coco.onnx", 416, OTHERS),
}

# Without a model in the settings: the first of these that loads and is fast enough on this PC.
DEFAULTS = {
    "coral_pcie": ["mobiledet-320"],
    "coral_usb": ["mobiledet-320"],
    "nvidia": ["dfine-s-640", "dfine-n-640"],
    "openvino_gpu": ["dfine-s-640", "dfine-n-640", "dfine-n-416"],
    "openvino_npu": ["dfine-n-640", "dfine-n-416"],
    "cpu": ["dfine-n-640", "dfine-n-416"],
}
# Slower than this, and the next model of the list gets its chance. The CPU may take long,
# because the smaller picture finds only half of the small things.
MAX_MS = {"cpu": 300}
MAX_MS_OTHER = 60

SIZES = {(m.size, m.size) for m in MODELS.values()}


def candidates(kind, wanted=None):
    """Names of models to try for this kind. A wanted model that does not run there is skipped."""
    names = list(DEFAULTS[kind])
    if wanted in MODELS and kind in MODELS[wanted].kinds:
        names = [wanted] + [n for n in names if n != wanted]
    return names
