"""Downloads with a fixed SHA-256, and unpacks what the detector needs of them.

`detector/build` makes the bundle with it. On a box, `python3 -m jiris_detect.pack nvidia`
fetches the optional package for NVIDIA. It needs only Python's standard library.
"""
import fnmatch
import hashlib
import io
import json
import os
import shutil
import sys
import tarfile
import tempfile
import time
import urllib.request
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))


def pins():
    with open(os.path.join(HERE, "pins.json"), encoding="utf-8") as f:
        return json.load(f)


def pack_dir():
    """Where the NVIDIA package of exactly this version belongs. Not in the bundle, because an
    update of JIris must not download it again."""
    base = os.environ.get("JIRIS_DETECT_NVIDIA", "/opt/jiris/detect-nvidia")
    hashes = "".join(p["sha256"] for p in pins()["nvidia"])
    return os.path.join(base, hashlib.sha256(hashes.encode()).hexdigest()[:12])


def _hash(path):
    with open(path, "rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def download(pin, folder):
    """Path of the file. A file that is there already with the right hash is used again."""
    os.makedirs(folder, exist_ok=True)
    path = os.path.join(folder, pin["sha256"][:16] + "-" + pin["url"].rsplit("/", 1)[1])
    if os.path.exists(path) and _hash(path) == pin["sha256"]:
        return path
    part = f"{path}.{os.getpid()}.part"
    for attempt in range(4):
        try:
            with urllib.request.urlopen(pin["url"], timeout=60) as r, open(part, "wb") as f:
                shutil.copyfileobj(r, f, 1 << 20)
            break
        except OSError:
            if attempt == 3:
                raise
            time.sleep(3 * (attempt + 1))
    found = _hash(part)
    if found != pin["sha256"]:
        os.unlink(part)
        raise SystemExit(f"{pin['url']}: SHA-256 is {found}, not {pin['sha256']}")
    os.replace(part, path)
    return path


def _deb(path):
    """Name and bytes of each file in a .deb: an ar archive with data.tar.* in it."""
    with open(path, "rb") as f:
        assert f.read(8) == b"!<arch>\n", path
        while head := f.read(60):
            size = int(head[48:58])
            data = f.read(size + size % 2)
            if head[:16].startswith(b"data.tar"):
                with tarfile.open(fileobj=io.BytesIO(data[:size])) as tar:
                    for m in tar:
                        if m.isfile():
                            yield m.name.removeprefix("./"), tar.extractfile(m).read()


def _files(pin, path):
    if path.endswith(".whl"):
        with zipfile.ZipFile(path) as z:
            for name in z.namelist():
                if not name.endswith("/") and ".." not in name.split("/"):
                    yield name, z.read(name)
    elif path.endswith(".deb"):
        yield from _deb(path)
    else:
        with open(path, "rb") as f:
            yield pin["url"].rsplit("/", 1)[1], f.read()


def unpack(pin, path, root):
    """Copies the files of a pin into root/<into>. `keep` renames, `drop` leaves out."""
    for name, data in _files(pin, path):
        if "keep" in pin:
            target = next((new for old, new in pin["keep"].items() if fnmatch.fnmatch(name, old)),
                          None)
            if target is None:
                continue
        elif any(fnmatch.fnmatch(name, p) for p in pin.get("drop", [])):
            continue
        else:
            target = name
        target = os.path.join(root, pin["into"], target)
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with open(target, "wb") as f:
            f.write(data)
        os.chmod(target, 0o644)


def nvidia():
    """Everything or nothing: the folder gets its name only when it is complete."""
    target = pack_dir()
    if os.path.isdir(target):
        print(target)
        return
    base = os.path.dirname(target)
    os.makedirs(base, exist_ok=True)
    need = 3 * sum(p["size"] for p in pins()["nvidia"])
    if shutil.disk_usage(base).free < need:
        raise SystemExit(f"{base} needs {need / 1e9:.1f} GB of free space")
    # The folder that a stopped download left behind is of no use.
    for name in os.listdir(base):
        if name.startswith(".new-"):
            shutil.rmtree(os.path.join(base, name))
    new = tempfile.mkdtemp(prefix=".new-", dir=base)
    try:
        for pin in pins()["nvidia"]:
            keep = os.environ.get("JIRIS_DETECT_DOWNLOADS")
            path = download(pin, keep or os.path.join(new, "downloads"))
            unpack(pin, path, new)
            if not keep:
                os.unlink(path)
        shutil.rmtree(os.path.join(new, "downloads"), ignore_errors=True)
        os.chmod(new, 0o755)
        os.rename(new, target)
    except BaseException:
        shutil.rmtree(new, ignore_errors=True)
        raise
    # Keep the package of the version before, because an update of JIris can be undone.
    others = [os.path.join(base, n) for n in os.listdir(base) if n != os.path.basename(target)]
    for old in sorted(others, key=os.path.getmtime)[:-1]:
        shutil.rmtree(old)
    print(target)


if __name__ == "__main__":
    if sys.argv[1:] != ["nvidia"]:
        raise SystemExit("usage: python3 -m jiris_detect.pack nvidia")
    nvidia()
