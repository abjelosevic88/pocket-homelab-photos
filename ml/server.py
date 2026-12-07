"""Pocket Photos ML add-on: smart search, faces and text in photos for the
Pocket library (LIBRARY_DRIVER=native). Pocket Photos sends it pictures it
already made (the 1440 px preview) and keeps everything it answers in its
own SQLite; this service keeps nothing but its model files.

Endpoints (all JSON out):

  GET  /health            what is loaded: {"ok", "features": {name: {"state", "model", "error"}}}
  POST /embed             a picture (image/* body) or {"text": "..."} (application/json)
                          -> {"model", "embedding": [512 floats, unit length]}
  POST /faces[?boxes=x1,y1,x2,y2;...]
                          a picture; boxes are faces already known (fractions of the picture)
                          -> {"model", "given": [{"box", "embedding", "aligned"}...] in the same order,
                              "found": [{"box", "score", "embedding"}...] every face it sees}
  POST /ocr               a picture -> {"model", "text", "lines": [{"text", "score", "box"}]}

Each feature (embed, faces, ocr) is loaded on its own (ML_FEATURES), so one
that fails to load doesn't take the others down. Models are fetched once into
ML_CACHE at pinned revisions and checked against their SHA-256.

Licences of what it runs: CLIP ViT-B/32 (OpenAI, MIT; ONNX export by Xenova),
YuNet (MIT) and SFace (Apache-2.0) from the OpenCV model zoo, PP-OCRv3 through
RapidOCR (Apache-2.0).
"""

import hashlib
import json
import logging
import os
import sys
import threading
import time
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from io import BytesIO
from urllib.parse import parse_qs, urlparse

import numpy as np
from PIL import Image, ImageOps

VERSION = "0.1.0"
CACHE = os.environ.get("ML_CACHE", "/cache")
PORT = int(os.environ.get("ML_PORT", "3003"))
THREADS = int(os.environ.get("ML_THREADS", "0") or 0)  # onnxruntime threads per model (0: its own choice)
TOKEN = os.environ.get("ML_TOKEN", "")
FEATURES = [f.strip() for f in os.environ.get("ML_FEATURES", "embed,faces,ocr").split(",") if f.strip()]
MAX_BODY = 64 << 20
Image.MAX_IMAGE_PIXELS = 120_000_000

log = logging.getLogger("pocket-photos-ml")

HF = "https://huggingface.co"
CLIP_REV = "6b7c523703ae26e39be4b03774966f8571c7f523"
YUNET_REV = "3cc26e7f1014a5ee5d74a42acee58bafc9d0a310"
SFACE_REV = "3d7082438a6e4551e840c9b2bb60b71e8da4b524"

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
    "ocr": {"model": "rapidocr-ppocrv3", "files": {}},  # the models come inside the rapidocr package
}


class Unavailable(Exception):
    """The feature isn't loaded (off, still loading or failed)."""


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


def session(path):
    import onnxruntime as ort
    o = ort.SessionOptions()
    if THREADS > 0:
        o.intra_op_num_threads = THREADS
        o.inter_op_num_threads = 1
    return ort.InferenceSession(path, sess_options=o, providers=["CPUExecutionProvider"])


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
        self.vision = session(files["vision.onnx"])
        self.text = session(files["text.onnx"])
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


# ---------- faces: YuNet finds them, SFace tells them apart ----------

class Faces:
    MIN_SCORE = 0.8
    MIN_SIDE = 20  # px on the picture sent (the 1440 px preview)

    def __init__(self, files):
        import cv2
        self.cv2 = cv2
        self.det = cv2.FaceDetectorYN.create(files["yunet.onnx"], "", (320, 320), 0.6, 0.3, 5000)
        self.rec = cv2.FaceRecognizerSF.create(files["sface.onnx"], "")

    def detect(self, bgr, limit=1600):
        """Faces on a picture: rows of x, y, w, h, 5 landmarks, score (in its pixels)."""
        h, w = bgr.shape[:2]
        s = min(1.0, limit / max(w, h))
        img = bgr if s == 1.0 else self.cv2.resize(bgr, (round(w * s), round(h * s)), interpolation=self.cv2.INTER_AREA)
        self.det.setInputSize((img.shape[1], img.shape[0]))
        _, rows = self.det.detect(img)
        if rows is None:
            return np.zeros((0, 15), dtype=np.float32)
        rows = rows.copy()
        rows[:, :14] /= s
        return rows

    def embed_row(self, bgr, row):
        aligned = self.rec.alignCrop(bgr, row)
        return unit(self.rec.feature(aligned))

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
        return unit(self.rec.feature(face)), False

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
    def __init__(self, name, cls):
        self.name, self.cls = name, cls
        self.state, self.error, self.impl = "off", "", None
        self.lock = threading.Lock()  # OpenCV's finder isn't safe to share; one picture at a time per feature

    def load(self):
        self.state = "loading"
        t = time.time()
        try:
            files = fetch(self.name)
            self.impl = self.cls(files)
            self.state = "ready"
            log.info("%s ready (%s) in %.1fs", self.name, MODELS[self.name]["model"], time.time() - t)
        except Exception as e:  # noqa: BLE001 - shown in /health, the others keep working
            self.state, self.error = "failed", str(e)[:400]
            log.exception("%s failed to load", self.name)

    def get(self):
        if self.state != "ready":
            raise Unavailable(f"{self.name} is {self.state}" + (f": {self.error}" if self.error else ""))
        return self.impl

    def info(self):
        d = {"state": self.state, "model": MODELS[self.name]["model"]}
        if self.error:
            d["error"] = self.error
        return d


FEATS = {"embed": Feature("embed", Clip), "faces": Feature("faces", Faces), "ocr": Feature("ocr", OCR)}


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


class Handler(BaseHTTPRequestHandler):
    server_version = "pocket-photos-ml/" + VERSION
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # quiet: one line per error only
        pass

    def reply(self, code, obj):
        b = json.dumps(obj, separators=(",", ":")).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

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
            self.reply(200, {"ok": True, "version": VERSION, "features": feats})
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
                f = FEATS["embed"]
                clip = f.get()
                if self.headers.get("Content-Type", "").startswith("application/json"):
                    text = str(json.loads(body or b"{}").get("text", "")).strip()
                    if not text:
                        raise BadInput("no text")
                    v = clip.words(text[:1000])
                else:
                    v = clip.image(picture(body))
                self.reply(200, {"model": MODELS["embed"]["model"], "embedding": v.round(6).tolist()})
            elif u.path == "/faces":
                f = FEATS["faces"]
                faces = f.get()
                boxes = parse_boxes(parse_qs(u.query).get("boxes", [""])[0])
                im = picture(body)
                with f.lock:
                    given, found = faces.run(im, boxes)
                self.reply(200, {"model": MODELS["faces"]["model"], "width": im.size[0], "height": im.size[1], "given": given, "found": found})
            elif u.path == "/ocr":
                f = FEATS["ocr"]
                ocr = f.get()
                im = picture(body)
                with f.lock:
                    lines = ocr.run(im)
                self.reply(200, {"model": MODELS["ocr"]["model"], "text": "\n".join(x["text"] for x in lines), "lines": lines})
            else:
                self.reply(404, {"error": "not found"})
        except Unavailable as e:
            self.reply(503, {"error": str(e), "code": "unavailable"})
        except BadInput as e:
            self.reply(400, {"error": str(e)})
        except Exception as e:  # noqa: BLE001
            log.exception("%s", u.path)
            self.reply(500, {"error": str(e)[:300]})


def main():
    logging.basicConfig(level=os.environ.get("LOG_LEVEL", "INFO").upper(), stream=sys.stdout,
                        format="%(asctime)s %(levelname)s %(message)s")
    unknown = [f for f in FEATURES if f not in FEATS]
    if unknown:
        log.warning("ML_FEATURES: unknown %s (known: embed, faces, ocr)", ",".join(unknown))
    srv = ThreadingHTTPServer(("0.0.0.0", PORT), Handler)
    srv.daemon_threads = True
    log.info("Pocket Photos ML %s on :%d, features %s, cache %s", VERSION, PORT, ",".join(FEATURES), CACHE)
    for name in FEATURES:
        if name in FEATS:
            FEATS[name].state = "loading"
    # one after another: three model loads at once would need their memory at once
    threading.Thread(target=lambda: [FEATS[n].load() for n in FEATURES if n in FEATS], daemon=True).start()
    srv.serve_forever()


if __name__ == "__main__":
    main()
