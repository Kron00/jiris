# Object detection

For agents. `detector/` is a process of its own, `jiris-detect.service`. The recorder sends it small
RGB pictures over a Unix socket and gets boxes back. A crash of a driver never touches recording.

## Parts

| File | What it does |
|---|---|
| `detector/jiris_detect/server.py` | The socket, the choice of a detector, failover. Only Python's standard library |
| `detector/jiris_detect/hardware.py` | Finds accelerators in `/sys`. Loads no library |
| `detector/jiris_detect/worker.py` | One detector in a child process |
| `detector/jiris_detect/engines.py` | Coral (LiteRT), CPU and Intel (OpenVINO), NVIDIA (ONNX Runtime) |
| `detector/jiris_detect/models.py` | Labels, models, and which kind uses which model |
| `detector/jiris_detect/pins.json` | Every download with its SHA-256 and license |
| `detector/build` | Makes the folder for the bundle |
| `detector/evaluate.py` | Measures speed and accuracy |
| `detector/udev/` | The rule that lets the service use a Coral |

## Protocol

Unix stream socket `JIRIS_DETECT_SOCKET`, default `/run/jiris-detect/detect.sock`, mode 0660, group
`jiris`. Lines are JSON.

- **Status**, from the server, after connecting and after every change:
  `{"active":"coral_usb","model":"mobiledet-320","width":320,"height":320,"labels":[...],"detectors":[{"id":"coral_usb:0","kind":"coral_usb","name":"...","state":"ready","problem":null,"ms":7.1}]}`
- **Settings**, from the client, at any time:
  `{"configure":{"order":["coral_pcie","coral_usb","nvidia","openvino_gpu","openvino_npu","cpu"],"model":null}}`
- **Picture**: `{"id":7,"width":320,"height":320}`, a line feed, then width × height × 3 bytes RGB.
- **Answer**: `{"id":7,"ms":8.0,"boxes":[{"label":"person","score":0.87,"box":[x,y,w,h]}]}` or
  `{"id":7,"error":"no_detector"}` or `"detector_failed"`.

What the client has to know:

- A status can come between two answers. Tell them apart by `detectors`.
- **`active` and `model` are `null` while one detector has failed and the next one starts,** mostly for
  one or two seconds. `width` and `height` keep their last values. Pictures sent in this time wait for
  up to 10 seconds and then get an answer from the next detector.
- After a change of size, pictures in the size of any other model still work. All other sizes are
  bad input.
- The recorder stretches a picture to the size, without bars: the models learned with stretched pictures. With bars,
  `dfine-n-640` found fewer small persons (AP50 0.50 instead of 0.56).
- Bad input closes the connection. More than 8 open pictures are not an error: the server reads on
  when it has answered some.
- Boxes with a score below 0.1 are not sent. Two boxes on the same thing are reduced to one.
- The first status waits up to 10 seconds for a detector after a start.
- Settings are not stored. Send them after each connect.
- An empty or missing `order` or `model` means no wish: the usual order, and the model that fits.
- A kind that is not in `order` is not used. The CPU is always the last way out, even if it is missing
  there. A `model` that the kind cannot run is ignored for that kind.

States: `ready` (in use), `unused` (could run, or was not tried), `failed`, `missing_driver`. An
unplugged one leaves the list. `problem` is `code: detail`. The codes are `no_driver`, `no_runtime`,
`no_access`, `load_failed`, `device_error`, `crashed`, `timeout` and `bug`. The detail is for agents
and logs. The app must show its own words for each code.

## How it behaves

- It looks at `/sys` every 2 seconds. An unplugged detector is replaced after 3 to 6 seconds, or at
  once when a picture fails.
- A failed detector gets a new try after 30 seconds, then 1, 2, 4 ... up to 10 minutes. One that was
  plugged in again gets it at once.
- If a detector needs more than 5 seconds to start, the CPU works until it is ready.
- Without a set model, a worker takes the first of its list that loads and is fast enough.
- The CPU uses half of the cores, at most 4, with a low priority.

## Models

Measured with `detector/evaluate.py` on 441 pictures of COCO val2017 with free licenses. AP50 is best
at 1. "Night" is the same pictures, gray, dark and noisy. "Small" is below 32 × 32 pixels in the
original. Coral results come from the same int8 model on the CPU, before the Edge TPU compiler.

| Model | For | Person | Car | Dog | Cat | Small person | Small car | Person, night | Car, night |
|---|---|---|---|---|---|---|---|---|---|
| `dfine-s-640` | NVIDIA, Intel GPU | 0.82 | 0.75 | 0.80 | 0.89 | 0.65 | 0.67 | 0.59 | 0.52 |
| `dfine-n-640` | CPU, NPU | 0.78 | 0.66 | 0.79 | 0.85 | 0.56 | 0.55 | 0.53 | 0.41 |
| `dfine-n-416` | very slow CPUs | 0.59 | 0.43 | 0.68 | 0.83 | 0.25 | 0.23 | not run | not run |
| `mobiledet-320` | Coral | 0.56 | 0.36 | 0.71 | 0.87 | 0.20 | 0.14 | 0.43 | 0.27 |
| `efficientdet-lite1-384` | Coral, by choice | 0.63 | 0.50 | 0.73 | 0.78 | 0.32 | 0.34 | 0.45 | 0.28 |

**The Coral saves CPU, but on a full squished frame it sees less than the CPU does.** `internal/watch`
therefore decodes each camera at its native aspect ratio in full-range BT.601 YUV420p (up to 1280 × 720) and
cuts aspect-preserving motion-guided ROI crops around up to two connected motion clusters, remapping
and merging the boxes back into full-frame coordinates (`internal/watch/crop.go`). For vehicles
(`needsMove`), only full-frame boxes set position and movement so a crop sliding past parked cars
cannot cause false vehicle events; people and animals get the full ROI gains. Measured with
`detector/evaluate.py MODEL --distant [--night]` on 100 16:9 1080p distant-person scenes (crops are
centered on the known pasted region, representing a best-case ROI upper bound):

| Model | Condition | Person AP50 (full → ROI) | Person recall (full → ROI) | Car AP50 (full → ROI) |
|---|---|---|---|---|
| `mobiledet-320` | day | 0.16 → **0.39** | 0.13 → **0.39** | 0.07 → **0.22** |
| `mobiledet-320` | night | 0.12 → **0.30** | 0.09 → **0.27** | 0.03 → **0.22** |
| `dfine-n-640` | day | 0.33 → **0.55** | 0.26 → **0.46** | 0.24 → **0.31** |
| `dfine-n-640` | night | 0.25 → **0.38** | 0.19 → **0.34** | 0.15 → **0.24** |

`efficientdet-lite1-384` is stronger on uncropped frames but slower, and its scores are lower: at a score of 0.5 it
found 37% of the persons, at a precision of 0.94. Use about 0.3 with it.

Other candidates in the same test: YOLOX-S (person 0.76, car 0.69, twice as slow as D-FINE-N),
YOLOX-Tiny (0.69, 0.57), RF-DETR-Nano (0.79, 0.73, slower than D-FINE-N, weaker on small things).
**Do not use `onnx-community/dfine_n_coco-ONNX`:** the file is broken (person 0.20). Ours is
`dfine-nano-coco-ONNX`.

## Accelerators

What was run for real, on a Ryzen 5 3600 with Linux 7.3 and Python 3.14, and what was not:

| Kind | State | Time per picture |
|---|---|---|
| CPU | **Runs for real**, also inside the systemd sandbox | `dfine-n-640`: 31 ms with 4 threads (p95 32 ms), 48 ms with 2, 90 ms with 1. `dfine-n-416`: 20 ms. `dfine-s-640`: 109 ms |
| Coral, USB and PCIe | **Not tested on hardware.** The real library loads and says that there is no device. The model files are compiled for the Edge TPU. The code runs with a fake library | Google's figures, not ours: about 9 ms for `mobiledet-320`, 56 ms for `efficientdet-lite1-384` |
| NVIDIA | **Not tested on hardware.** All libraries of the package load, and CUDA says that there is no device | unknown |
| Intel GPU and NPU | **Not tested.** Finding them is tested with a made-up `/sys` | unknown |

Sizes: the bundle folder has 294 MB (117 MB as `tar.zst`). OpenVINO is 157 MB of it, the models 70 MB,
NumPy 42 MB, LiteRT 15 MB. The NVIDIA package is a download of 1.3 GB and has 2 GB on the disk. The
service needs about 180 MB of memory with the CPU.

### Coral, USB

Needs `libusb-1.0-0` (Ubuntu) and `detector/udev/60-jiris-detect.rules` in `/etc/udev/rules.d`. It
appears as `1a6e:089a`, gets its firmware from the library, leaves the bus and comes back as
`18d1:9302`. The library is the build for normal speed (`-std`), which runs cooler than `-max`. The
same Coral opens only once, so stop Frigate or similar first.

### Coral, PCIe

Needs the kernel modules `gasket` and `apex`. Google archived its driver, and Ubuntu 26.04 has no
package for it. The fork
[coserotondo/gasket-driver](https://github.com/coserotondo/gasket-driver) (GPL-2.0) at commit
`31492b4ce67f` compiles for 7.0.0-56 and 7.3.0-23 of Ubuntu. It was not loaded on a PC. To compile it:

```sh
make -C /usr/src/linux-headers-$(uname -r) M=$PWD/src modules
```

It is not in the bundle. Open questions for the installer: DKMS needs the kernel headers and gcc on the
box, and with Secure Boot the module needs a signature that the firmware trusts. Without the driver,
the state is `missing_driver`, and the next kind works.
[apex-rs](https://github.com/0x1337F00D/apex-rs) is a new driver in Rust for 7.3, still experimental.

### Intel graphics and NPU

OpenVINO is in the bundle. Graphics also need the Ubuntu package `intel-opencl-icd`. Compiled programs
stay in `/var/cache/jiris-detect`. The NPU needs Intel's user driver, which Ubuntu 26.04 does not have.

### NVIDIA

Needs the driver (595 is in Ubuntu 26.04) and an optional package of ONNX Runtime and CUDA 13, which
means a GTX 16, RTX 20 or newer. As root, with internet:

```sh
/opt/jiris/current/detector/bin/jiris-detect fetch-nvidia
```

It writes `/opt/jiris/detect-nvidia/<id>`. The id belongs to the versions in `pins.json`, so an update
of JIris downloads it again only when they change. The service has no network, so it cannot do this
itself. `/dev/nvidia-uvm` has to exist before the service starts (`nvidia-modprobe -u`).

## Build, run and test

```sh
detector/build                                  # detector/out, pinned downloads in ~/.cache
JIRIS_DETECT_SOCKET=/tmp/detect.sock detector/out/bin/jiris-detect
python3 -m unittest tests.test_detect           # about 30 seconds
```

The bundle needs the folder as `detector/` in `/opt/jiris/current`, the udev rule and the group `jiris`.
It uses `/usr/bin/python3` of Ubuntu 26.04 (3.14). All packages have wheels for it. Python 3.15 needs
new pins.

Without `detector/out`, the tests of the real models and libraries are skipped. The Coral test compiles
`tests/fake_edgetpu.c` with the headers of the real library. It runs a real Edge TPU model in LiteRT up
to the point where the Coral would calculate.
