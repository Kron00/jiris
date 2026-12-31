#!/usr/bin/env python3
"""Measures the models on this PC: time per picture, and what they find.

  uv run --no-project --python 3.14 --with pillow detector/evaluate.py MODEL [--night] [--kind cpu]

The pictures are 441 of COCO val2017, only those with a free license (CC BY, CC BY-SA, no known
copyright, US government). They stay in ~/.cache/jiris-detector, never in this repo. `--night`
makes them gray, dark and noisy, like a camera with infrared light. The boxes come from the same
code that the server runs. A Coral model runs here as its twin for the CPU: the same int8 numbers
before the compiler for the Edge TPU. So its results count for a Coral, and its time does not.

AP50: 1 is perfect. Recall and precision are at a score of 0.5. Small is below 32x32 pixels.
"""
import argparse
import collections
import concurrent.futures
import json
import os
import random
import sys
import time
import urllib.request
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
BUNDLE = os.environ.get("JIRIS_DETECT_BUNDLE", os.path.join(HERE, "out"))
CACHE = os.path.expanduser("~/.cache/jiris-detector/coco")
sys.path[:0] = [os.path.join(BUNDLE, "site"), HERE]
import numpy as np  # noqa: E402
from PIL import Image  # noqa: E402

from jiris_detect import engines, pack  # noqa: E402
from jiris_detect.models import CORAL, LABELS, MODELS  # noqa: E402

FREE = {4, 5, 7, 8}  # ids of the licenses in COCO
ANNOTATIONS = {
    "url": "http://images.cocodataset.org/annotations/annotations_trainval2017.zip",
    "sha256": "113a836d90195ee1f884e704da6304dfaaecff1f023f49b6ca93c4aaae470268"}
TWINS = "https://raw.githubusercontent.com/google-coral/test_data/104342d2d3480b3e66203073dac24f4e2dbb4c41/"


def pictures():
    """The slice: always the same pictures. Some have none of our labels."""
    data = json.loads(zipfile.ZipFile(pack.download(ANNOTATIONS, CACHE)).read(
        "annotations/instances_val2017.json"))
    names = {c["id"]: c["name"] for c in data["categories"]}
    images = {i["id"]: i for i in data["images"] if i["license"] in FREE}
    objects = collections.defaultdict(list)
    for a in data["annotations"]:
        if a["image_id"] in images and names[a["category_id"]] in LABELS:
            objects[a["image_id"]].append((names[a["category_id"]], a["bbox"], a["iscrowd"],
                                           a["area"]))
    rng = random.Random(1)

    def pick(pool, n):
        pool = sorted(pool)
        rng.shuffle(pool)
        return pool[:n]
    chosen = set()
    for label, n in (("car", 150), ("dog", 60), ("cat", 60), ("person", 200)):
        chosen |= set(pick([i for i, o in objects.items() if any(x[0] == label for x in o)], n))
    chosen |= set(pick([i for i in images if i not in objects], 60))
    folder = os.path.join(CACHE, "img")
    os.makedirs(folder, exist_ok=True)

    def fetch(i):
        path = os.path.join(folder, images[i]["file_name"])
        if not os.path.exists(path):
            urllib.request.urlretrieve(
                "http://images.cocodataset.org/val2017/" + images[i]["file_name"], path + ".part")
            os.replace(path + ".part", path)
        return path
    with concurrent.futures.ThreadPoolExecutor(16) as pool:
        paths = list(pool.map(fetch, sorted(chosen)))
    return [(p, images[i]["width"], images[i]["height"], objects.get(i, []))
            for p, i in zip(paths, sorted(chosen))]


def night(image):
    gray = np.asarray(image.convert("L"), np.float32) / 255
    noise = np.random.default_rng(1).normal(0, 0.03, gray.shape)
    dark = np.clip((0.03 + 0.35 * gray ** 1.6 + noise) * 1.6, 0, 1)
    return Image.fromarray((dark * 255).astype(np.uint8)).convert("RGB")


class Twin(engines.Coral):
    def __init__(self, model):  # noqa: super().__init__ needs a Coral
        from ai_edge_litert.interpreter import Interpreter
        name = model.file.replace("_edgetpu", "")
        path = os.path.join(CACHE, name)
        if not os.path.exists(path):
            urllib.request.urlretrieve(TWINS + name, path)
        self.net = Interpreter(path, num_threads=engines.threads())
        self.net.allocate_tensors()
        self.input = self.net.get_input_details()[0]["index"]
        self.outputs = [o["index"] for o in self.net.get_output_details()]
        self.size = model.size


def overlap(a, b):
    w = min(a[0] + a[2], b[0] + b[2]) - max(a[0], b[0])
    h = min(a[1] + a[3], b[1] + b[3]) - max(a[1], b[1])
    both = max(w, 0) * max(h, 0)
    return both / (a[2] * a[3] + b[2] * b[3] - both + 1e-9)


def score(results, label, small=False):
    """AP50, recall and precision for a label. Crowds, and big things with `small`, are left out."""
    found, total = [], 0
    for (_, width, height, objects), boxes in results:
        truth = []
        for name, (x, y, w, h), crowd, area in objects:
            if name == label:
                skip = crowd or small and area > 32 * 32
                truth.append([(x / width, y / height, w / width, h / height), skip, False])
                total += not skip
        for box in boxes:
            if box["label"] != label:
                continue
            free = [t for t in truth if t[1] or not t[2]]
            best = max(free, key=lambda t: (overlap(box["box"], t[0]), not t[1]), default=None)
            if best and overlap(box["box"], best[0]) >= 0.5:
                if not best[1]:
                    best[2] = True
                    found.append((box["score"], 1))
            elif not (small and box["box"][2] * width * box["box"][3] * height > 32 * 32):
                found.append((box["score"], 0))
    found.sort(key=lambda f: -f[0])
    right = np.cumsum([f[1] for f in found] or [0])
    precision = right / np.arange(1, len(right) + 1)
    recall = right / max(total, 1)
    best = np.maximum.accumulate(precision[::-1])[::-1]
    ap = np.mean([best[recall >= r][0] if (recall >= r).any() else 0
                  for r in np.linspace(0, 1, 101)])
    n = sum(f[0] >= 0.5 for f in found)
    return ap, recall[n - 1] if n else 0, precision[n - 1] if n else 0


def main():
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("model", choices=MODELS)
    parser.add_argument("--night", action="store_true")
    parser.add_argument("--kind", default="cpu", help="cpu, openvino_gpu, nvidia, coral_usb, ...")
    args = parser.parse_args()
    model = MODELS[args.model]
    if model.kinds == CORAL and args.kind not in CORAL:
        engine = Twin(model)
    else:
        engine = engines.load({"kind": args.kind, "key": "", "name": args.kind, "bundle": BUNDLE,
                               "pack": pack.pack_dir()}, model)
    results, times = [], []
    for item in pictures():
        image = Image.open(item[0]).convert("RGB")
        image = (night(image) if args.night else image).resize((model.size, model.size),
                                                               Image.BILINEAR)
        data = image.tobytes()
        start = time.perf_counter()
        boxes = engine.infer(data, model.size, model.size)
        times.append((time.perf_counter() - start) * 1000)
        results.append((item, boxes))
    print(f"{args.model} {'night' if args.night else 'day'}: {len(results)} pictures, "
          f"{np.median(times):.1f} ms (95%: {np.percentile(times, 95):.1f})")
    for label, small in (("person", False), ("car", False), ("dog", False), ("cat", False),
                         ("person", True), ("car", True)):
        ap, recall, precision = score(results, label, small)
        print(f"  {'small ' if small else ''}{label:7} AP50 {ap:.2f}  recall {recall:.2f}  "
              f"precision {precision:.2f}")


if __name__ == "__main__":
    main()
