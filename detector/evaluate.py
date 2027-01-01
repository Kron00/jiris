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
        self._input = self.net.tensor(self.net.get_input_details()[0]["index"])
        self._outputs = [self.net.tensor(o["index"]) for o in self.net.get_output_details()]
        self.size = model.size


def _group(label):
    return "vehicle" if label in ("car", "truck", "bus") else label


def _containment(a, b):
    iw = max(0.0, min(a[0] + a[2], b[0] + b[2]) - max(a[0], b[0]))
    ih = max(0.0, min(a[1] + a[3], b[1] + b[3]) - max(a[1], b[1]))
    area_a = a[2] * a[3]
    return (iw * ih) / area_a if area_a > 0 else 0.0


def _needs_move(label):
    return label in ("car", "truck", "bus", "bicycle", "motorcycle", "boat")


def _merge(full, crop_items):
    """Same remap/merge logic as internal/watch/crop.go: clipped crop fragments (and crop
    vehicles overlapping full-frame vehicles) are dropped unconditionally, crop scores are never
    transferred onto full-frame vehicles, and nested boxes only collapse when at least one box
    came from a crop."""
    full_list = [dict(b) for b in full]
    roi_list = []
    for box, clipped in crop_items:
        vehicle = _needs_move(box["label"])
        eff_clipped = vehicle or clipped
        if eff_clipped:
            g = _group(box["label"])
            suppressed = False
            for fb in full_list:
                if _group(fb["label"]) != g or fb["score"] < 0.25:
                    continue
                if overlap(box["box"], fb["box"]) > 0.45 or _containment(box["box"], fb["box"]) > 0.65:
                    if not vehicle and box["score"] > fb["score"] and box["label"] == fb["label"]:
                        fb["score"] = box["score"]
                    suppressed = True
                    break
            if suppressed:
                continue
        roi_list.append((dict(box), True, eff_clipped))
    merged = [(b, False, False) for b in full_list] + roi_list
    merged.sort(key=lambda item: (1 if item[2] else 0, -item[0]["score"]))
    kept = []
    for box, from_roi, clipped in merged:
        g = _group(box["label"])
        vehicle = _needs_move(box["label"])
        area_c = box["box"][2] * box["box"][3]
        dup = False
        for kbox, k_roi, _ in kept:
            if _group(kbox["label"]) != g:
                continue
            if overlap(kbox["box"], box["box"]) > 0.55:
                if not (vehicle and from_roi and not k_roi) and box["score"] > kbox["score"] and box["label"] == kbox["label"]:
                    kbox["score"] = box["score"]
                dup = True
                break
            if (from_roi or k_roi) and area_c > 0:
                area_k = kbox["box"][2] * kbox["box"][3]
                if area_k > 0:
                    nested = max(_containment(box["box"], kbox["box"]), _containment(kbox["box"], box["box"]))
                    ratio = min(area_c, area_k) / max(area_c, area_k)
                    if nested > 0.85 and ratio >= 0.20:
                        if not (vehicle and from_roi and not k_roi) and box["score"] > kbox["score"] and box["label"] == kbox["label"]:
                            kbox["score"] = box["score"]
                        dup = True
                        break
        if not dup:
            kept.append((box, from_roi, clipped))
    return [k[0] for k in kept]


def _roi_box(blob, work_w, work_h, det_size):
    """Aspect-preserving square-ish motion ROI matching internal/watch/crop.go."""
    mx, my, mw, mh = blob
    min_side = min(work_h, max(det_size * 3 // 4, 224)) if det_size <= 416 else min(
        work_h, max(det_size * 9 // 16, 360))
    side = max(int(mw * work_w * 1.35), int(mh * work_h * 1.35), min_side)
    cw, ch = min(side, work_w), min(side, work_h)
    if cw >= work_w * 82 // 100 and ch >= work_h * 82 // 100:
        return None
    cx, cy = int((mx + mw / 2) * work_w), int((my + mh / 2) * work_h)
    x0 = max(0, min(work_w - cw, cx - cw // 2))
    y0 = max(0, min(work_h - ch, cy - ch // 2))
    return x0, y0, x0 + cw, y0 + ch


def _infer_with_rois(engine, image, blobs, size):
    w, h = image.size
    full_im = image.resize((size, size), Image.BILINEAR)
    t0 = time.perf_counter()
    full_boxes = engine.infer(full_im.tobytes(), size, size)
    elapsed = (time.perf_counter() - t0) * 1000
    crop_items = []
    for blob in blobs:
        rect = _roi_box(blob, w, h, size)
        if rect is None:
            continue
        x0, y0, x1, y1 = rect
        cw, ch = x1 - x0, y1 - y0
        crop_im = image.crop(rect).resize((size, size), Image.BILINEAR)
        t1 = time.perf_counter()
        raw = engine.infer(crop_im.tobytes(), size, size)
        elapsed += (time.perf_counter() - t1) * 1000
        for cb in raw:
            bx, by, bw, bh = cb["box"]
            clipped = ((x0 > 0 and bx < 0.05) or (y0 > 0 and by < 0.05)
                       or (x1 < w and bx + bw > 0.95) or (y1 < h and by + bh > 0.95))
            crop_items.append(({
                "label": cb["label"],
                "score": cb["score"],
                "box": [(x0 + bx * cw) / w, (y0 + by * ch) / h, bw * cw / w, bh * ch / h],
            }, clipped))
    return _merge(full_boxes, crop_items), elapsed


def _distant_scenes(all_pics, is_night=False, limit=100):
    """Builds 16:9 1080p distant-person scenes from real COCO images placed on empty COCO scenes.
    Motion ROI is the exact pasted region (simulating pixel-diff motion, not object boxes)."""
    person_pics = [p for p in all_pics if any(o[0] == "person" and not o[2] for o in p[3])][:limit]
    bg_pics = [p for p in all_pics if not p[3]]
    scenes = []
    for idx, item in enumerate(person_pics):
        bg = Image.open(bg_pics[idx % len(bg_pics)][0]).convert("RGB").resize(
            (1920, 1080), Image.BILINEAR)
        fg = Image.open(item[0]).convert("RGB")
        fw, fh = item[1], item[2]
        scale = min(640 / fw, 360 / fh)
        nw, nh = max(1, int(fw * scale)), max(1, int(fh * scale))
        ox = 200 + (idx * 317) % (1920 - nw - 400)
        oy = 120 + (idx * 193) % (1080 - nh - 240)
        canvas = bg.copy()
        canvas.paste(fg.resize((nw, nh), Image.BILINEAR), (ox, oy))
        if is_night:
            canvas = night(canvas)
        objs = [(name, (ox + x * scale, oy + y * scale, bw * scale, bh * scale), crowd,
                 bw * scale * bh * scale)
                for name, (x, y, bw, bh), crowd, _ in item[3]]
        scenes.append((canvas, (None, 1920, 1080, objs), (ox / 1920, oy / 1080, nw / 1920, nh / 1080)))
    return scenes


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
    parser.add_argument("--distant", action="store_true",
                        help="compare full-frame vs 1280x720 working frame + motion ROI on 16:9 distant scenes")
    args = parser.parse_args()
    model = MODELS[args.model]
    if model.kinds == CORAL and args.kind not in CORAL:
        engine = Twin(model)
    else:
        engine = engines.load({"kind": args.kind, "key": "", "name": args.kind, "bundle": BUNDLE,
                               "pack": pack.pack_dir()}, model)
    if args.distant:
        scenes = _distant_scenes(pictures(), is_night=args.night)
        res_full, res_roi, t_full, t_roi = [], [], [], []
        for canvas, item, blob in scenes:
            full_im = canvas.resize((model.size, model.size), Image.BILINEAR)
            t0 = time.perf_counter()
            res_full.append((item, engine.infer(full_im.tobytes(), model.size, model.size)))
            t_full.append((time.perf_counter() - t0) * 1000)
            work = canvas.resize((1280, 720), Image.BILINEAR)
            boxes, ms = _infer_with_rois(engine, work, [blob], model.size)
            res_roi.append((item, boxes))
            t_roi.append(ms)
        mode = "night" if args.night else "day"
        for tag, res, ts in (("full-only ", res_full, t_full), ("motion-ROI", res_roi, t_roi)):
            print(f"{args.model} {mode} distant {tag}: {len(res)} scenes, "
                  f"{np.median(ts):.1f} ms (95%: {np.percentile(ts, 95):.1f})")
            for label in ("person", "car"):
                ap, recall, precision = score(res, label, False)
                print(f"  {label:7} AP50 {ap:.2f}  recall {recall:.2f}  precision {precision:.2f}")
        return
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
