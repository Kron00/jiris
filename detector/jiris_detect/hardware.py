"""Finds accelerators by reading /sys. It loads no driver library, so it cannot crash."""
import glob
import os
from dataclasses import dataclass

CORAL_USB = {("1a6e", "089a"), ("18d1", "9302")}  # before and after it got its firmware


@dataclass
class Device:
    kind: str
    key: str  # where it is plugged in. Stays the same when a Coral starts its firmware.
    name: str
    problem: str | None = None  # why it cannot be used: "code: detail"
    signature: str = ""  # changes when the device was plugged in again


def _read(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            return f.read().strip()
    except OSError:
        return ""


def _driver(device):
    link = os.path.join(device, "driver")
    return os.path.basename(os.path.realpath(link)) if os.path.exists(link) else ""


def _usable(node):
    return os.access(node, os.R_OK | os.W_OK)


def _coral_usb(root):
    for d in sorted(glob.glob(f"{root}/sys/bus/usb/devices/*")):
        ids = (_read(d + "/idVendor"), _read(d + "/idProduct"))
        if ids not in CORAL_USB:
            continue
        bus, num = _read(d + "/busnum"), _read(d + "/devnum")
        node = f"{root}/dev/bus/usb/{int(bus or 0):03}/{int(num or 0):03}"
        problem = None
        if not _usable(node):
            problem = "no_access: the udev rule for the Coral is missing"
        yield Device("coral_usb", os.path.basename(d), "Coral USB Accelerator", problem,
                     f"{ids[1]}:{num}")


def _pci(root):
    for d in sorted(glob.glob(f"{root}/sys/bus/pci/devices/*")):
        yield d, _read(d + "/vendor"), _read(d + "/device"), _read(d + "/class")


def _coral_pcie(root, d, key):
    nodes = [os.path.basename(p) for p in glob.glob(f"{root}/sys/class/apex/apex_*")
             if os.path.realpath(p + "/device") == os.path.realpath(d)]
    problem = None
    if not nodes:
        problem = "no_driver: the kernel module apex is not loaded"
    elif not _usable(f"{root}/dev/{nodes[0]}"):
        problem = f"no_access: /dev/{nodes[0]}"
    return Device("coral_pcie", key, "Coral PCIe Accelerator", problem)


def _nvidia(root, d, key, pack):
    name = "NVIDIA GPU"
    for line in _read(f"{root}/proc/driver/nvidia/gpus/{key}/information").splitlines():
        if line.startswith("Model:"):
            name = line.split(":", 1)[1].strip()
    problem = None
    if _driver(d) != "nvidia":
        problem = f"no_driver: the kernel uses {_driver(d) or 'no driver'}"
    elif not os.path.isdir(pack):
        problem = "no_runtime: the optional NVIDIA package is not installed"
    elif not _usable(f"{root}/dev/nvidiactl"):
        problem = "no_access: /dev/nvidiactl"
    return Device("nvidia", key, name, problem)


def _intel(root, d, key, kind, name, nodes, library, package):
    found = glob.glob(f"{d}/{nodes}")
    problem = None
    if not found:
        problem = f"no_driver: the kernel uses {_driver(d) or 'no driver'}"
    elif not glob.glob(root + library):
        problem = f"no_runtime: {package} is not installed"
    else:
        folder = "dri" if kind == "openvino_gpu" else "accel"
        node = f"{root}/dev/{folder}/{os.path.basename(found[0])}"
        if not _usable(node):
            problem = f"no_access: /dev/{folder}/{os.path.basename(found[0])}"
    return Device(kind, key, name, problem)


def _cpu(root):
    for line in _read(f"{root}/proc/cpuinfo").splitlines():
        if line.startswith("model name"):
            return " ".join(line.split(":", 1)[1].split())
    return "CPU"


def scan(root="/", pack="/nonexistent"):
    """Every accelerator of this PC, and the CPU. `root` is another folder in the tests."""
    root = root.rstrip("/")
    found = list(_coral_usb(root))
    for d, vendor, device, cls in _pci(root):
        key = os.path.basename(d)
        if (vendor, device) == ("0x1ac1", "0x089a"):
            found.append(_coral_pcie(root, d, key))
        elif vendor == "0x10de" and cls.startswith("0x03"):
            found.append(_nvidia(root, d, key, pack))
        elif vendor == "0x8086" and cls.startswith("0x03"):
            found.append(_intel(root, d, key, "openvino_gpu", "Intel GPU", "drm/renderD*",
                                "/etc/OpenCL/vendors/intel*.icd", "intel-opencl-icd"))
        elif vendor == "0x8086" and cls.startswith("0x1200"):
            found.append(_intel(root, d, key, "openvino_npu", "Intel NPU", "accel/accel*",
                                "/usr/lib/x86_64-linux-gnu/libze_intel_*pu.so*",
                                "the NPU driver of Intel"))
    found.append(Device("cpu", "cpu", _cpu(root)))
    return found
