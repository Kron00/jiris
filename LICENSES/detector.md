# What the detector contains

`detector/build` downloads these and puts them into the bundle. Each is unchanged, except that
parts that the detector does not use are left out. The texts are in `Apache-2.0.txt` and in the
`*.dist-info` folders of the Python packages. The list with all details is
`detector/jiris_detect/pins.json`, and a test checks that both have the same hashes.

## numpy 2.5.5

- License: BSD-3-Clause
- Contains OpenBLAS (BSD-3-Clause) and the GCC runtime (GPL-3.0 with the runtime exception)
- <https://files.pythonhosted.org/packages/a4/1f/fcdce1061fba2bfb2e9bfda01fbd8132d5f7522a4f7c8e2b2f629d54ee38/numpy-2.5.5-cp314-cp314-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl>
- SHA-256 `c48960d420e90cf305cb1fde0d4e6082cc90512cda87a9acf0b6e04e91cf4abe`, 15.7 MB

## openvino 2026.5.1

- License: Apache-2.0
- Contains oneTBB, oneDNN (Apache-2.0) and hwloc (BSD-3-Clause)
- <https://files.pythonhosted.org/packages/84/2b/cf1ae84b3c967e322924f6188c28ce1664f19a0b09cac62675c649e3077e/openvino-2026.5.1-23908-cp314-cp314-manylinux_2_28_x86_64.whl>
- SHA-256 `709dbaabd833f09168af59236409db0862e2a825b028de3c0bcdc5f48a4a1ac8`, 60.6 MB

## ai-edge-litert 2.5.0

- License: Apache-2.0
- LiteRT of Google. Only its interpreter is in the bundle
- <https://files.pythonhosted.org/packages/16/84/57824dde615cbbf161ad0ccd9c360148c7f3698ae6855b31ac1fb72e98d8/ai_edge_litert-2.5.0-cp314-cp314-manylinux_2_27_x86_64.whl>
- SHA-256 `da58ebd084b14d9fdffc0aede7e8a8cb4dc3cf859b2a9996a7b75d89b3d34b98`, 20.4 MB

## libedgetpu 16.0tf2.19.1-1

- License: Apache-2.0
- Driver library of Google for the Coral, built by the community (feranick/libedgetpu). Needs `libusb-1.0-0` of Ubuntu (LGPL-2.1), which is not in the bundle
- <https://github.com/feranick/libedgetpu/releases/download/16.0TF2.19.1-1/libedgetpu1-std_16.0tf2.19.1-1.ubuntu24.04_amd64.deb>
- SHA-256 `5010e68411e22cafb135950c7322c769d4041fa5c2d2c11eaf638500fde3f357`, 0.4 MB

## SSDLite MobileDet

- License: Apache-2.0
- Model from google-coral/test_data, made with the TensorFlow object detection API. Trained on COCO 2017
- <https://raw.githubusercontent.com/google-coral/test_data/104342d2d3480b3e66203073dac24f4e2dbb4c41/ssdlite_mobiledet_coco_qat_postprocess_edgetpu.tflite>
- SHA-256 `b69e508ef2a670e06b80bd3e5559a827d5cd8d557c95d5e332cbf1d31d434a2e`, 5.4 MB

## EfficientDet-Lite1

- License: Apache-2.0
- Model from google-coral/test_data, made with TensorFlow Lite Model Maker. Trained on COCO 2017
- <https://raw.githubusercontent.com/google-coral/test_data/104342d2d3480b3e66203073dac24f4e2dbb4c41/efficientdet_lite1_384_ptq_edgetpu.tflite>
- SHA-256 `635dd33cf5be42c74996fd582b5dbb73ca5f448e607d8203d66bde1685fdd493`, 8.0 MB

## D-FINE-N

- License: Apache-2.0
- Model of Peterande/D-FINE. ONNX file of onnx-community, from ustc-community/dfine-nano-coco. Trained on COCO 2017
- <https://huggingface.co/onnx-community/dfine-nano-coco-ONNX/resolve/89df95b0e8575ff9879f13351bafe69bbe8e6823/onnx/model.onnx>
- SHA-256 `f7febe9695cd6f71120abbeb0642d3d6b6c6bcc36f0ba1d79b66d302b5860814`, 15.4 MB

## D-FINE-S

- License: Apache-2.0
- Model of Peterande/D-FINE. ONNX file of onnx-community, from ustc-community/dfine_s_coco. Trained on COCO 2017
- <https://huggingface.co/onnx-community/dfine_s_coco-ONNX/resolve/a3cf03147a9b86c78475139115c8ac142577352d/onnx/model.onnx>
- SHA-256 `cd8a49a945feda6d28c6304ae8ae85c2759ba1d78a5a83a22c5ce8db82ef7238`, 41.5 MB

## Only on boxes with NVIDIA graphics

The box downloads these from PyPI itself when its owner turns it on. They are not in the bundle,
because of their size, and because the license of the NVIDIA parts is not a free one. It allows
using them. JIris does not pass them on.

- onnxruntime-gpu 1.32.0: MIT, 251 MB, <https://files.pythonhosted.org/packages/3f/dd/96aa2326c63667e65282733ce6fa1206389f9f62a62d19187ffb4523b311/onnxruntime_gpu-1.32.0-cp314-cp314-manylinux_2_28_x86_64.whl>
- nvidia-cudnn-cu13 9.29.0.40: NVIDIA cuDNN license, 498 MB, <https://files.pythonhosted.org/packages/b7/93/026d80a7faa58a6df3e2fbefb68f8951362d62d91ef9a7f2cea3d586612f/nvidia_cudnn_cu13-9.29.0.40-py3-none-manylinux_2_27_x86_64.whl>
- nvidia-cublas 13.11.0.59: NVIDIA CUDA EULA, 401 MB, <https://files.pythonhosted.org/packages/04/00/2e4c5fea10635a4c722f5d6e6b854ab6846ece521c0f78c6fe873a84e937/nvidia_cublas-13.11.0.59-py3-none-manylinux1_x86_64.manylinux_2_5_x86_64.whl>
- nvidia-curand 10.4.5.76: NVIDIA CUDA EULA, 77 MB, <https://files.pythonhosted.org/packages/ba/87/2019ee052c035e2e7d41bfd2c9eee424972b547113d6f2583d5ffb52dd95/nvidia_curand-10.4.5.76-py3-none-manylinux_2_27_x86_64.whl>
- nvidia-cuda-runtime 13.5.76: NVIDIA CUDA EULA, 3 MB, <https://files.pythonhosted.org/packages/88/50/3e587a53bc63b696945a9d40b61c30d4bf96d811883fd84f0b745a3981ce/nvidia_cuda_runtime-13.5.76-py3-none-manylinux2014_x86_64.manylinux_2_17_x86_64.whl>
- nvidia-cuda-nvrtc 13.5.79: NVIDIA CUDA EULA, 59 MB, <https://files.pythonhosted.org/packages/8e/1d/dcba3aded6bd4a14f9dea04e701681969a2fdfe59e8e5eeb3c5559dcc294/nvidia_cuda_nvrtc-13.5.79-py3-none-manylinux2010_x86_64.manylinux_2_12_x86_64.whl>

## Not used

- Ultralytics YOLO: AGPL-3.0.
- D-FINE with Objects365: the terms of that data set allow only research.
- DEIMv2 with DINOv3: the license of DINOv3 is not a free one.
