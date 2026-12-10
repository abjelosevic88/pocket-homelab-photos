"""Pocket Photos ML add-on: smart search, faces and text in photos for the
Pocket library (LIBRARY_DRIVER=native). Pocket Photos sends it pictures it
already made (the 1440 px preview) and keeps everything it answers in its
own SQLite; this service keeps nothing but its model files.

Endpoints (all JSON out):

  GET  /health            what is loaded: {"ok", "device", "features": {name: {"state", "model", "loaded",
                          "device", "error"}}}
  POST /embed             a picture (image/* body) or {"text": "...", "language": "english" | "multilingual"}
                          (application/json) -> {"model", "text_model", "embedding": [512 floats, unit length]}
  POST /faces[?model=sface|buffalo_l&boxes=x1,y1,x2,y2;...]
                          a picture; boxes are faces already known (fractions of the picture)
                          -> {"model", "given": [{"box", "embedding", "aligned"}...] in the same order,
                              "found": [{"box", "score", "embedding"}...] every face it sees}
  POST /ocr               a picture -> {"model", "text", "lines": [{"text", "score", "box"}]}

Each feature (embed, faces, ocr) is loaded on its own (ML_FEATURES), so one
that fails to load doesn't take the others down. Models are fetched once into
ML_CACHE at pinned revisions and checked against their SHA-256.

Words in other languages ("multilingual") are read by a second text model made
to land in the same place as CLIP's English one, so the photos' vectors stay
as they are. It is fetched and loaded the first time a search asks for it
(meanwhile /embed answers 503 with code "loading").

A model not used for ML_MODEL_TTL seconds (default 300; 0 = never) is let go
to give its memory back, and loaded again (a second or two) when next needed.

ML_DEVICE picks where models run: "cpu", "gpu" (an Intel GPU through OpenVINO:
the openvino image and /dev/dri) or "auto" (the default: the GPU when there is
one this image can use). Smart search (CLIP) and faces (YuNet + SFace) use it.

Licences of what it runs: CLIP ViT-B/32 (OpenAI, MIT; ONNX export by Xenova),
clip-ViT-B-32-multilingual-v1 (sentence-transformers, Apache-2.0), YuNet (MIT)
and SFace (Apache-2.0) from the OpenCV model zoo, PP-OCRv3 through RapidOCR
(Apache-2.0).
"""

import ctypes
import gc
import hashlib
import json
import struct
import logging
import os
import sys
import threading
import time
import urllib.request
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from io import BytesIO
from urllib.parse import parse_qs, urlparse

import numpy as np
from PIL import Image, ImageOps

VERSION = "0.4.1"
CACHE = os.environ.get("ML_CACHE", "/cache")
PORT = int(os.environ.get("ML_PORT", "3003"))
THREADS = int(os.environ.get("ML_THREADS", "0") or 0)  # onnxruntime threads per model (0: its own choice)
TOKEN = os.environ.get("ML_TOKEN", "")
FEATURES = [f.strip() for f in os.environ.get("ML_FEATURES", "embed,faces,ocr").split(",") if f.strip()]
FACE_MODEL = os.environ.get("ML_FACE_MODEL", "sface").strip().lower() or "sface"
TTL = float(os.environ.get("ML_MODEL_TTL", "300") or 0)  # seconds unused before a model is let go (0: never)
DEVICE = os.environ.get("ML_DEVICE", "auto").strip().lower() or "auto"
MAX_BODY = 64 << 20
Image.MAX_IMAGE_PIXELS = 120_000_000

log = logging.getLogger("pocket-photos-ml")

HF = "https://huggingface.co"
CLIP_REV = "6b7c523703ae26e39be4b03774966f8571c7f523"
YUNET_REV = "3cc26e7f1014a5ee5d74a42acee58bafc9d0a310"
SFACE_REV = "3d7082438a6e4551e840c9b2bb60b71e8da4b524"
BUFFALO_L_REV = "d09715916a0778919a770c343533641e250b8699"
BUFFALO_L = f"{HF}/immich-app/buffalo_l/resolve/{BUFFALO_L_REV}"
MCLIP_REV = "58edf8cada9e398793dca955574a48cbb7f18be2"
MCLIP = f"{HF}/sentence-transformers/clip-ViT-B-32-multilingual-v1/resolve/{MCLIP_REV}"

# What each feature runs: the name Pocket Photos stores beside every result (a
# new name means the library is worked through again), and the files.
MODELS = {
    "embed": {
        "model": "clip-vit-b32-openai",
        "files": {
            "vision.onnx": (f"{HF}/Xenova/clip-vit-base-patch32/resolve/{CLIP_REV}/onnx/vision_model.onnx",
                            "fd6e1402a588279d1723c7534d4bcba5bc0b14b47dfab0e46f8c47b8270d7d40"),
            "text.onnx": (f"{HF}/Xenova/clip-vit-base-patch32/resolve/{CLIP_REV}/onnx/text_model.onnx",
                          "3f6571f5bad13a97c469c1622e1cfc4d9aef78b79fdbfcff804ca357bfada8cc"),
            "tokenizer.json": (f"{HF}/Xenova/clip-vit-base-patch32/resolve/{CLIP_REV}/tokenizer.json",
                               "f7f3b7af117d467b58374797691a6438d3e6b9e9cef800dfd5dced7f697a90cd"),
        },
    },
    "faces": {
        "model": "yunet-2023mar+sface-2021dec",
        "files": {
            "yunet.onnx": (f"{HF}/opencv/face_detection_yunet/resolve/{YUNET_REV}/face_detection_yunet_2023mar.onnx",
                           "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4"),
            "sface.onnx": (f"{HF}/opencv/face_recognition_sface/resolve/{SFACE_REV}/face_recognition_sface_2021dec.onnx",
                           "0ba9fbfa01b5270c96627c4ef784da859931e02f04419c829e83484087c34e79"),
        },
    },
    # Immich's default high-accuracy face pipeline (SCRFD-10G + ArcFace w600k_r50, 512-dim), fetched on demand
    "faces_buffalo_l": {
        "model": "buffalo_l",
        "files": {
            "det_10g.onnx": (f"{BUFFALO_L}/detection/model.onnx",
                             "5838f7fe053675b1c7a08b633df49e7af5495cee0493c7dcf6697200b85b5b91"),
            "w600k_r50.onnx": (f"{BUFFALO_L}/recognition/model.onnx",
                               "4c06341c33c2ca1f86781dab0e829f88ad5b64be9fba56e56bc9ebdefc619e43"),
        },
    },
    "ocr": {"model": "rapidocr-ppocrv3", "files": {}},  # the models come inside the rapidocr package
    # words in 50+ languages, into CLIP ViT-B/32's space (the photos' vectors don't change)
    "multilingual": {
        "model": "clip-vit-b32-multilingual-v1",
        "files": {
            "text.onnx": (f"{MCLIP}/onnx/model.onnx", "ca09969eb6e0f36fb1622654d1b47ac2025f576794f48b249a50b78d4b70373f"),
            "dense.safetensors": (f"{MCLIP}/2_Dense/model.safetensors", "d12568dc7300970a4d3dbb49068ad16cd89b99840b74b026f8e48071e9414f74"),
            "tokenizer.json": (f"{MCLIP}/tokenizer.json", "5b4e1a8171c81dfd666ae40265b9530c6e0b3d53923fe8ac493dcc84229adf81"),
        },
    },
}


class Unavailable(Exception):
    """The feature isn't loaded (off, still loading or failed)."""


class Loading(Unavailable):
    """The feature is being fetched or loaded for its first use."""


class BadInput(Exception):
    pass


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    return h.hexdigest()


def fetch(feature):
    """The feature's files in the cache, downloaded once and checked."""
    d = os.path.join(CACHE, feature)
    os.makedirs(d, exist_ok=True)
    out = {}
    for name, (url, want) in MODELS[feature]["files"].items():
        p = os.path.join(d, name)
        if os.path.exists(p) and sha256(p) == want:
            out[name] = p
            continue
        log.info("downloading %s/%s", feature, name)
        tmp = p + ".part"
        req = urllib.request.Request(url, headers={"User-Agent": "pocket-photos-ml/" + VERSION})
        with urllib.request.urlopen(req, timeout=60) as r, open(tmp, "wb") as f:
            while True:
                b = r.read(1 << 20)
                if not b:
                    break
                f.write(b)
        got = sha256(tmp)
        if got != want:
            os.remove(tmp)
            raise RuntimeError(f"{name}: checksum {got} isn't the pinned {want}")
        os.replace(tmp, p)
        out[name] = p
    return out


def gpu_available():
    """An Intel GPU this image can use: OpenVINO's onnxruntime and a render node."""
    try:
        import onnxruntime as ort
    except ImportError:
        return False
    if "OpenVINOExecutionProvider" not in ort.get_available_providers():
        return False
    return any(n.startswith("renderD") for n in (os.listdir("/dev/dri") if os.path.isdir("/dev/dri") else []))


def session(path, gpu=False):
    """An onnxruntime session; on the GPU when asked and it works there, else the CPU.
    Returns (session, device)."""
    import onnxruntime as ort
    o = ort.SessionOptions()
    o.log_severity_level = 3  # suppress harmless initializer-in-inputs warnings (sface.onnx)
    if THREADS > 0:
        o.intra_op_num_threads = THREADS
        o.inter_op_num_threads = 1
    if gpu:
        try:
            cache = os.path.join(CACHE, "openvino")
            os.makedirs(cache, exist_ok=True)
            s = ort.InferenceSession(path, sess_options=o, providers=[
                ("OpenVINOExecutionProvider", {"device_type": "GPU", "precision": "FP32", "cache_dir": cache}), "CPUExecutionProvider"])
            if "OpenVINOExecutionProvider" in s.get_providers():
                return s, "gpu"
        except Exception as e:  # noqa: BLE001 - the CPU still works
            log.warning("GPU unavailable for %s, using the CPU: %s", os.path.basename(path), e)
    return ort.InferenceSession(path, sess_options=o, providers=["CPUExecutionProvider"]), "cpu"


def use_gpu():
    if DEVICE == "cpu":
        return False
    ok = gpu_available()
    if DEVICE == "gpu" and not ok:
        log.warning("ML_DEVICE=gpu but no usable GPU (needs the openvino image and /dev/dri): using the CPU")
    return ok


def give_memory_back():
    gc.collect()
    try:
        ctypes.CDLL("libc.so.6").malloc_trim(0)
    except Exception:  # noqa: BLE001 - not glibc: the memory is reused, just not returned
        pass


def picture(body):
    """The picture of a request, upright, RGB."""
    if not body:
        raise BadInput("no picture")
    try:
        im = Image.open(BytesIO(body))
        im = ImageOps.exif_transpose(im)
        return im.convert("RGB")
    except Exception as e:  # noqa: BLE001 - any decoder error is the caller's picture
        raise BadInput(f"not a picture this service can read: {e}") from e


def unit(v):
    v = np.asarray(v, dtype=np.float32).reshape(-1)
    n = float(np.linalg.norm(v))
    return v / n if n > 0 else v


# ---------- smart search: CLIP ----------

class Clip:
    MEAN = np.array([0.48145466, 0.4578275, 0.40821073], dtype=np.float32)
    STD = np.array([0.26862954, 0.26130258, 0.27577711], dtype=np.float32)

    def __init__(self, files):
        from tokenizers import Tokenizer
        gpu = use_gpu()
        self.vision, self.device = session(files["vision.onnx"], gpu)
        self.text, _ = session(files["text.onnx"], gpu)
        self.tok = Tokenizer.from_file(files["tokenizer.json"])
        self.tok.no_padding()
        self.tok.enable_truncation(77)
        self.vin = self.vision.get_inputs()[0].name
        self.vout = self._out(self.vision, "image_embeds")
        self.tin = [i.name for i in self.text.get_inputs()]
        self.tout = self._out(self.text, "text_embeds")

    @staticmethod
    def _out(s, want):
        names = [o.name for o in s.get_outputs()]
        return want if want in names else names[0]

    def image(self, im):
        w, h = im.size
        s = 224 / min(w, h)
        im = im.resize((max(224, round(w * s)), max(224, round(h * s))), Image.BICUBIC)
        w, h = im.size
        l, t = (w - 224) // 2, (h - 224) // 2
        im = im.crop((l, t, l + 224, t + 224))
        x = (np.asarray(im, dtype=np.float32) / 255.0 - self.MEAN) / self.STD
        x = x.transpose(2, 0, 1)[None]
        return unit(self.vision.run([self.vout], {self.vin: x})[0])

    def words(self, text):
        enc = self.tok.encode(text)
        ids = np.array([enc.ids], dtype=np.int64)
        feed = {}
        for n in self.tin:
            feed[n] = np.ones_like(ids) if n == "attention_mask" else ids
        return unit(self.text.run([self.tout], feed)[0])


class MultiText:
    """Words in many languages into CLIP ViT-B/32's space: a multilingual
    DistilBERT, its tokens averaged, then a 768 → 512 projection."""

    def __init__(self, files):
        from tokenizers import Tokenizer
        self.s, self.device = session(files["text.onnx"], use_gpu())
        self.names = [i.name for i in self.s.get_inputs()]
        self.tok = Tokenizer.from_file(files["tokenizer.json"])
        self.tok.no_padding()
        self.tok.enable_truncation(128)
        self.w = read_safetensor(files["dense.safetensors"])  # 512 × 768

    def words(self, text):
        enc = self.tok.encode(text)
        ids = np.array([enc.ids], dtype=np.int64)
        feed = {}
        for n in self.names:
            feed[n] = np.ones_like(ids) if n == "attention_mask" else (np.zeros_like(ids) if n == "token_type_ids" else ids)
        h = self.s.run(None, feed)[0][0]
        return unit(self.w @ h.mean(axis=0))


def read_safetensor(path):
    """The one float32 tensor of a .safetensors file (8-byte header size, JSON header, data)."""
    with open(path, "rb") as f:
        raw = f.read()
    n = struct.unpack("<Q", raw[:8])[0]
    head = json.loads(raw[8:8 + n])
    keys = [k for k in head if k != "__metadata__"]
    if len(keys) != 1 or head[keys[0]]["dtype"] != "F32":
        raise RuntimeError("unexpected projection file")
    t = head[keys[0]]
    a, b = t["data_offsets"]
    return np.frombuffer(raw[8 + n + a:8 + n + b], dtype=np.float32).reshape(t["shape"]).copy()


# ---------- faces: YuNet finds them, SFace tells them apart ----------

# Standard 5-point reference landmarks on the 112x112 aligned face (matches OpenCV FaceRecognizerSF::alignCrop).
_FACE_REF = np.array([
    [38.2946, 51.6963],
    [73.5318, 51.5014],
    [56.0252, 71.7366],
    [41.5493, 92.3655],
    [70.7299, 92.2041],
], dtype=np.float64)

_YUNET_SIZE = 640
_YUNET_GRIDS = {
    s: tuple(a.reshape(-1) for a in np.meshgrid(np.arange(_YUNET_SIZE // s, dtype=np.float32),
                                                np.arange(_YUNET_SIZE // s, dtype=np.float32)))
    for s in (8, 16, 32)
}


def _umeyama_2d(src, dst):
    """Exact 2D similarity transform from 5 face landmarks to the 112x112 template."""
    src_m = src.mean(axis=0)
    dst_m = dst.mean(axis=0)
    sc = src - src_m
    dc = dst - dst_m
    cov = (dc.T @ sc) / len(src)
    u, s, vt = np.linalg.svd(cov)
    d = np.ones(2, dtype=np.float64)
    if np.linalg.det(u) * np.linalg.det(vt) < 0:
        d[1] = -1.0
    rot = u @ np.diag(d) @ vt
    var = float((sc ** 2).sum()) / len(src)
    scale = float((s * d).sum()) / var if var > 0 else 1.0
    t = dst_m - scale * (rot @ src_m)
    m = np.zeros((2, 3), dtype=np.float32)
    m[:, :2] = scale * rot
    m[:, 2] = t
    return m


class Faces:
    MIN_SCORE = 0.8
    MIN_SIDE = 20  # px on the picture sent (the 1440 px preview)
    DET_THRESH = 0.6
    NMS_THRESH = 0.3

    def __init__(self, files):
        import cv2
        self.cv2 = cv2
        gpu = use_gpu()
        self.det, det_dev = session(files["yunet.onnx"], gpu)
        self.rec, rec_dev = session(files["sface.onnx"], gpu)
        self.device = "gpu" if (det_dev == "gpu" or rec_dev == "gpu") else "cpu"
        self.det_in = self.det.get_inputs()[0].name
        self.det_outs = [o.name for o in self.det.get_outputs()]
        self.rec_in = self.rec.get_inputs()[0].name

    def detect(self, bgr):
        """Faces on a picture: rows of x, y, w, h, 5 landmarks, score (in its pixels)."""
        h, w = bgr.shape[:2]
        if h < 1 or w < 1:
            return np.zeros((0, 15), dtype=np.float32)
        s = _YUNET_SIZE / max(w, h)
        nw, nh = max(1, round(w * s)), max(1, round(h * s))
        interp = self.cv2.INTER_AREA if s < 1.0 else self.cv2.INTER_LINEAR
        canvas = np.zeros((_YUNET_SIZE, _YUNET_SIZE, 3), dtype=np.uint8)
        canvas[:nh, :nw] = self.cv2.resize(bgr, (nw, nh), interpolation=interp)
        inp = canvas.astype(np.float32).transpose(2, 0, 1)[None]
        outs = dict(zip(self.det_outs, self.det.run(self.det_outs, {self.det_in: inp})))
        parts = []
        for stride in (8, 16, 32):
            cls = np.clip(outs[f"cls_{stride}"][0, :, 0], 0.0, 1.0)
            obj = np.clip(outs[f"obj_{stride}"][0, :, 0], 0.0, 1.0)
            sc = np.sqrt(cls * obj)
            keep = np.where(sc >= self.DET_THRESH)[0]
            if len(keep) == 0:
                continue
            gx, gy = _YUNET_GRIDS[stride]
            gx, gy = gx[keep], gy[keep]
            bb = outs[f"bbox_{stride}"][0, keep]
            kp = outs[f"kps_{stride}"][0, keep]
            cx = (gx + bb[:, 0]) * stride
            cy = (gy + bb[:, 1]) * stride
            bw = np.exp(bb[:, 2]) * stride
            bh = np.exp(bb[:, 3]) * stride
            x1 = cx - bw / 2
            y1 = cy - bh / 2
            lm = np.empty((len(keep), 10), dtype=np.float32)
            for k in range(5):
                lm[:, 2 * k] = (gx + kp[:, 2 * k]) * stride
                lm[:, 2 * k + 1] = (gy + kp[:, 2 * k + 1]) * stride
            parts.append(np.column_stack([x1, y1, bw, bh, lm, sc[keep]]).astype(np.float32))
        if not parts:
            return np.zeros((0, 15), dtype=np.float32)
        rows = np.concatenate(parts, axis=0)
        idxs = self.cv2.dnn.NMSBoxes(rows[:, :4].tolist(), rows[:, 14].tolist(), self.DET_THRESH, self.NMS_THRESH, top_k=5000)
        if len(idxs) == 0:
            return np.zeros((0, 15), dtype=np.float32)
        rows = rows[np.asarray(idxs).reshape(-1)]
        rows[:, :14] /= s
        return rows

    def _feature(self, face_bgr):
        inp = face_bgr[:, :, ::-1].astype(np.float32).transpose(2, 0, 1)[None]
        return unit(self.rec.run(None, {self.rec_in: inp})[0])

    def embed_row(self, bgr, row):
        lm = row[4:14].reshape(5, 2).astype(np.float64)
        m = _umeyama_2d(lm, _FACE_REF)
        aligned = self.cv2.warpAffine(bgr, m, (112, 112), borderValue=0)
        return self._feature(aligned)

    def embed_box(self, bgr, box):
        """A face where a box says it is: found again in the area around it to
        align it by its eyes, nose and mouth; else the box itself, squared."""
        h, w = bgr.shape[:2]
        x1, y1, x2, y2 = box[0] * w, box[1] * h, box[2] * w, box[3] * h
        bw, bh = max(1.0, x2 - x1), max(1.0, y2 - y1)
        cx1, cy1 = int(max(0, x1 - bw * 0.6)), int(max(0, y1 - bh * 0.6))
        cx2, cy2 = int(min(w, x2 + bw * 0.6)), int(min(h, y2 + bh * 0.6))
        crop = bgr[cy1:cy2, cx1:cx2]
        if crop.shape[0] >= 8 and crop.shape[1] >= 8:
            # small faces are enlarged: the finder needs about 30 px or more
            up = max(1.0, min(4.0, 160 / max(bw, bh)))
            if up > 1.0:
                crop = self.cv2.resize(crop, (round(crop.shape[1] * up), round(crop.shape[0] * up)), interpolation=self.cv2.INTER_CUBIC)
            rows = self.detect(crop)
            best, best_iou = None, 0.3
            want = ((x1 - cx1) * up, (y1 - cy1) * up, (x2 - cx1) * up, (y2 - cy1) * up)
            for r in rows:
                if r[14] < 0.5:
                    continue
                i = iou(want, (r[0], r[1], r[0] + r[2], r[1] + r[3]))
                if i > best_iou:
                    best, best_iou = r, i
            if best is not None:
                return self.embed_row(crop, best), True
        # not found again: the box, squared around its middle
        side = max(bw, bh)
        mx, my = (x1 + x2) / 2, (y1 + y2) / 2
        sx1, sy1 = int(max(0, mx - side / 2)), int(max(0, my - side / 2))
        sx2, sy2 = int(min(w, mx + side / 2)), int(min(h, my + side / 2))
        if sx2 - sx1 < 4 or sy2 - sy1 < 4:
            return None, False
        face = self.cv2.resize(bgr[sy1:sy2, sx1:sx2], (112, 112), interpolation=self.cv2.INTER_AREA)
        return self._feature(face), False

    def run(self, im, boxes):
        bgr = np.asarray(im)[:, :, ::-1].copy()
        h, w = bgr.shape[:2]
        given = []
        for b in boxes:
            e, aligned = self.embed_box(bgr, b)
            given.append({"box": b, "embedding": None if e is None else e.round(6).tolist(), "aligned": aligned})
        found = []
        for r in self.detect(bgr):
            score = float(r[14])
            if score < self.MIN_SCORE or min(r[2], r[3]) < self.MIN_SIDE:
                continue
            box = [clamp(r[0] / w), clamp(r[1] / h), clamp((r[0] + r[2]) / w), clamp((r[1] + r[3]) / h)]
            found.append({"box": [round(v, 5) for v in box], "score": round(score, 4), "embedding": self.embed_row(bgr, r).round(6).tolist()})
        return given, found


_SCRFD_ANCHORS = {
    s: np.repeat(np.stack(np.meshgrid(np.arange(_YUNET_SIZE // s, dtype=np.float32),
                                      np.arange(_YUNET_SIZE // s, dtype=np.float32)), axis=-1).reshape(-1, 2) * s, 2, axis=0)
    for s in (8, 16, 32)
}


class BuffaloFaces(Faces):
    """High-accuracy face model (Immich's buffalo_l: SCRFD-10G + ArcFace w600k_r50, 512-dim)."""
    MIN_SCORE = 0.65
    DET_THRESH = 0.5
    NMS_THRESH = 0.4

    def __init__(self, files):
        import cv2
        self.cv2 = cv2
        gpu = use_gpu()
        self.det, det_dev = session(files["det_10g.onnx"], gpu)
        self.rec, rec_dev = session(files["w600k_r50.onnx"], gpu)
        self.device = "gpu" if (det_dev == "gpu" or rec_dev == "gpu") else "cpu"
        self.det_in = self.det.get_inputs()[0].name
        self.rec_in = self.rec.get_inputs()[0].name

    def detect(self, bgr):
        h, w = bgr.shape[:2]
        if h < 1 or w < 1:
            return np.zeros((0, 15), dtype=np.float32)
        s = _YUNET_SIZE / max(w, h)
        nw, nh = max(1, round(w * s)), max(1, round(h * s))
        interp = self.cv2.INTER_AREA if s < 1.0 else self.cv2.INTER_LINEAR
        canvas = np.zeros((_YUNET_SIZE, _YUNET_SIZE, 3), dtype=np.uint8)
        canvas[:nh, :nw] = self.cv2.resize(bgr, (nw, nh), interpolation=interp)
        inp = ((canvas[:, :, ::-1].astype(np.float32) - 127.5) / 128.0).transpose(2, 0, 1)[None]
        outs = self.det.run(None, {self.det_in: inp})
        parts = []
        for idx, stride in enumerate((8, 16, 32)):
            sc = outs[idx].reshape(-1)
            keep = np.where(sc >= self.DET_THRESH)[0]
            if len(keep) == 0:
                continue
            ctrs = _SCRFD_ANCHORS[stride][keep]
            bb = outs[idx + 3][keep] * stride
            kp = outs[idx + 6][keep] * stride
            x1 = ctrs[:, 0] - bb[:, 0]
            y1 = ctrs[:, 1] - bb[:, 1]
            x2 = ctrs[:, 0] + bb[:, 2]
            y2 = ctrs[:, 1] + bb[:, 3]
            lm = np.empty((len(keep), 10), dtype=np.float32)
            for k in range(5):
                lm[:, 2 * k] = ctrs[:, 0] + kp[:, 2 * k]
                lm[:, 2 * k + 1] = ctrs[:, 1] + kp[:, 2 * k + 1]
            parts.append(np.column_stack([x1, y1, x2 - x1, y2 - y1, lm, sc[keep]]).astype(np.float32))
        if not parts:
            return np.zeros((0, 15), dtype=np.float32)
        rows = np.concatenate(parts, axis=0)
        idxs = self.cv2.dnn.NMSBoxes(rows[:, :4].tolist(), rows[:, 14].tolist(), self.DET_THRESH, self.NMS_THRESH, top_k=5000)
        if len(idxs) == 0:
            return np.zeros((0, 15), dtype=np.float32)
        rows = rows[np.asarray(idxs).reshape(-1)]
        rows[:, :14] /= s
        return rows

    def _feature(self, face_bgr):
        inp = ((face_bgr[:, :, ::-1].astype(np.float32) - 127.5) / 127.5).transpose(2, 0, 1)[None]
        return unit(self.rec.run(None, {self.rec_in: inp})[0])


def clamp(v):
    return float(min(1.0, max(0.0, v)))


def iou(a, b):
    ix = max(0.0, min(a[2], b[2]) - max(a[0], b[0]))
    iy = max(0.0, min(a[3], b[3]) - max(a[1], b[1]))
    inter = ix * iy
    u = (a[2] - a[0]) * (a[3] - a[1]) + (b[2] - b[0]) * (b[3] - b[1]) - inter
    return inter / u if u > 0 else 0.0


# ---------- text in photos: PP-OCRv3 through RapidOCR ----------

class OCR:
    MIN_SCORE = 0.6

    def __init__(self, _files):
        from rapidocr_onnxruntime import RapidOCR
        kw = {}
        if THREADS > 0:
            kw["intra_op_num_threads"] = THREADS
        self.eng = RapidOCR(**kw)

    def run(self, im):
        w, h = im.size
        res, _ = self.eng(np.asarray(im)[:, :, ::-1])
        lines = []
        for box, text, score in res or []:
            score = float(score)
            text = str(text).strip()
            if not text or score < self.MIN_SCORE:
                continue
            xs = [p[0] for p in box]
            ys = [p[1] for p in box]
            lines.append({"text": text, "score": round(score, 4),
                          "box": [round(clamp(min(xs) / w), 5), round(clamp(min(ys) / h), 5), round(clamp(max(xs) / w), 5), round(clamp(max(ys) / h), 5)]})
        return lines


# ---------- loading ----------

class Feature:
    """One feature's model: fetched and checked once, loaded, let go after
    ML_MODEL_TTL seconds unused and loaded again on its next use."""

    def __init__(self, name, cls, on_demand=False):
        self.name, self.cls, self.on_demand = name, cls, on_demand
        self.state, self.error, self.impl, self.files = "off", "", None, None
        self.device = ""
        self.lock = threading.Lock()  # OpenCV's finder isn't safe to share; one picture at a time per feature
        self.cond = threading.Condition()
        self.active, self.last = 0, time.time()

    def load(self):
        with self.cond:
            self.state, self.error = "loading", ""
        t = time.time()
        try:
            files = fetch(self.name)
            impl = self.cls(files)
            with self.cond:
                self.files, self.impl, self.state, self.last = files, impl, "ready", time.time()
                self.device = getattr(impl, "device", "cpu")
            log.info("%s ready (%s, %s) in %.1fs", self.name, MODELS[self.name]["model"], self.device, time.time() - t)
        except Exception as e:  # noqa: BLE001 - shown in /health, the others keep working
            with self.cond:
                self.state, self.error = "failed", str(e)[:400]
            log.exception("%s failed to load", self.name)

    @contextmanager
    def use(self):
        """The loaded model for one request (loaded again first when it was let go)."""
        with self.cond:
            if self.state == "off" and self.on_demand:
                self.state = "loading"
                threading.Thread(target=self.load, daemon=True).start()
            if self.state == "loading":
                raise Loading(f"{self.name} is loading its model; try again shortly")
            if self.state != "ready":
                raise Unavailable(f"{self.name} is {self.state}" + (f": {self.error}" if self.error else ""))
            if self.impl is None:
                t = time.time()
                try:
                    self.impl = self.cls(self.files)
                except Exception as e:  # noqa: BLE001
                    self.state, self.error = "failed", str(e)[:400]
                    log.exception("%s failed to load again", self.name)
                    raise Unavailable(f"{self.name} failed to load: {e}") from e
                log.info("%s loaded again in %.1fs", self.name, time.time() - t)
            self.active += 1
            impl = self.impl
        try:
            yield impl
        finally:
            with self.cond:
                self.active -= 1
                self.last = time.time()

    def idle(self, ttl):
        """Lets the model go when unused for ttl seconds."""
        with self.cond:
            if self.impl is None or self.active or time.time() - self.last < ttl:
                return False
            self.impl = None
        log.info("%s let go after %.0fs unused", self.name, ttl)
        return True

    def info(self):
        with self.cond:
            d = {"state": self.state, "model": MODELS[self.name]["model"], "loaded": self.impl is not None}
            if self.device:
                d["device"] = self.device
            if self.error:
                d["error"] = self.error
        return d


FEATS = {"embed": Feature("embed", Clip), "faces": Feature("faces", Faces),
         "faces_buffalo_l": Feature("faces_buffalo_l", BuffaloFaces, on_demand="faces" in FEATURES),
         "ocr": Feature("ocr", OCR),
         "multilingual": Feature("multilingual", MultiText, on_demand="embed" in FEATURES)}
LANGUAGES = {"": "embed", "english": "embed", "multilingual": "multilingual"}
FACE_MODELS = {"": "faces_buffalo_l" if FACE_MODEL == "buffalo_l" else "faces", "sface": "faces", "buffalo_l": "faces_buffalo_l"}


def janitor():
    while True:
        time.sleep(min(30.0, max(5.0, TTL / 4)))
        if any([f.idle(TTL) for f in FEATS.values()]):
            give_memory_back()


def parse_boxes(v):
    out = []
    for part in (v or "").split(";"):
        if not part.strip():
            continue
        try:
            b = [float(x) for x in part.split(",")]
        except ValueError as e:
            raise BadInput("boxes are x1,y1,x2,y2 in fractions, separated by ;") from e
        if len(b) != 4 or not all(0 <= x <= 1 for x in b) or b[2] <= b[0] or b[3] <= b[1]:
            raise BadInput(f"not a box: {part}")
        out.append(b)
    if len(out) > 200:
        raise BadInput("at most 200 boxes")
    return out


# the other end closed the connection: normal when Pocket Photos gives up on an answer
CLIENT_GONE = (BrokenPipeError, ConnectionResetError, ConnectionAbortedError)


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def handle_error(self, request, client_address):
        if isinstance(sys.exc_info()[1], CLIENT_GONE):
            return
        super().handle_error(request, client_address)


class Handler(BaseHTTPRequestHandler):
    server_version = "pocket-photos-ml/" + VERSION
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # quiet: one line per error only
        pass

    def reply(self, code, obj):
        b = json.dumps(obj, separators=(",", ":")).encode()
        try:
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(b)))
            self.end_headers()
            self.wfile.write(b)
        except CLIENT_GONE:
            # the caller stopped waiting (a search typed on while a model loaded): nobody to answer, not an error
            self.close_connection = True
            log.debug("%s: the caller hung up before the answer", self.path)

    def authorized(self):
        if not TOKEN:
            return True
        return self.headers.get("Authorization", "") == "Bearer " + TOKEN

    def body(self):
        n = int(self.headers.get("Content-Length") or 0)
        if n > MAX_BODY:
            raise BadInput("too big")
        return self.rfile.read(n) if n > 0 else b""

    def do_GET(self):
        u = urlparse(self.path)
        if u.path in ("/health", "/healthz", "/"):
            feats = {k: f.info() for k, f in FEATS.items()}
            self.reply(200, {"ok": True, "version": VERSION, "device": DEVICE, "model_ttl": TTL, "features": feats})
            return
        self.reply(404, {"error": "not found"})

    def do_POST(self):
        u = urlparse(self.path)
        try:
            if not self.authorized():
                self.reply(401, {"error": "a token is needed (ML_TOKEN)"})
                return
            body = self.body()
            if u.path == "/embed":
                if self.headers.get("Content-Type", "").startswith("application/json"):
                    q = json.loads(body or b"{}")
                    text = str(q.get("text", "")).strip()
                    if not text:
                        raise BadInput("no text")
                    lang = str(q.get("language", "")).strip().lower()
                    if lang not in LANGUAGES:
                        raise BadInput("language: english or multilingual")
                    e = FEATS["embed"]
                    if LANGUAGES[lang] != "embed" and e.state != "ready":
                        # without the photos' model the other languages are no use either
                        raise (Loading if e.state == "loading" else Unavailable)("embed is " + e.state)
                    f = FEATS[LANGUAGES[lang]]
                    with f.use() as m:
                        v = m.words(text[:1000])
                    self.reply(200, {"model": MODELS["embed"]["model"], "text_model": MODELS[f.name]["model"], "embedding": v.round(6).tolist()})
                else:
                    im = picture(body)
                    with FEATS["embed"].use() as clip:
                        v = clip.image(im)
                    self.reply(200, {"model": MODELS["embed"]["model"], "embedding": v.round(6).tolist()})
            elif u.path == "/faces":
                qs = parse_qs(u.query)
                mkey = (qs.get("model", [""])[0] or "").strip().lower()
                if mkey not in FACE_MODELS:
                    raise BadInput("model: sface or buffalo_l")
                fname = FACE_MODELS[mkey]
                f = FEATS[fname]
                if not body:
                    # warm-up request: triggers on-demand download/load without needing a picture
                    with f.use():
                        pass
                    self.reply(200, {"model": MODELS[fname]["model"], "ready": True})
                    return
                boxes = parse_boxes(qs.get("boxes", [""])[0])
                im = picture(body)
                with f.use() as faces, f.lock:
                    given, found = faces.run(im, boxes)
                self.reply(200, {"model": MODELS[fname]["model"], "width": im.size[0], "height": im.size[1], "given": given, "found": found})
            elif u.path == "/ocr":
                f = FEATS["ocr"]
                im = picture(body)
                with f.use() as ocr, f.lock:
                    lines = ocr.run(im)
                self.reply(200, {"model": MODELS["ocr"]["model"], "text": "\n".join(x["text"] for x in lines), "lines": lines})
            else:
                self.reply(404, {"error": "not found"})
        except Loading as e:
            self.reply(503, {"error": str(e), "code": "loading"})
        except Unavailable as e:
            self.reply(503, {"error": str(e), "code": "unavailable"})
        except BadInput as e:
            self.reply(400, {"error": str(e)})
        except CLIENT_GONE:
            self.close_connection = True
        except Exception as e:  # noqa: BLE001
            log.exception("%s", u.path)
            self.reply(500, {"error": str(e)[:300]})


def main():
    logging.basicConfig(level=os.environ.get("LOG_LEVEL", "INFO").upper(), stream=sys.stdout,
                        format="%(asctime)s %(levelname)s %(message)s")
    unknown = [f for f in FEATURES if f not in FEATS]
    if unknown:
        log.warning("ML_FEATURES: unknown %s (known: embed, faces, ocr)", ",".join(unknown))
    srv = Server(("0.0.0.0", PORT), Handler)
    log.info("Pocket Photos ML %s on :%d, features %s, cache %s, device %s, models let go after %ss unused",
             VERSION, PORT, ",".join(FEATURES), CACHE, DEVICE, TTL or "never")
    for name in FEATURES:
        if name in FEATS:
            FEATS[name].state = "loading"
    # one after another: three model loads at once would need their memory at once
    threading.Thread(target=lambda: [FEATS[n].load() for n in FEATURES if n in FEATS], daemon=True).start()
    if TTL > 0:
        threading.Thread(target=janitor, daemon=True).start()
    srv.serve_forever()


if __name__ == "__main__":
    main()
