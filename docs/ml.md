# The ML add-on: smart search, faces, text in photos and duplicates

The Pocket library (`LIBRARY_DRIVER=native`) does smart search, faces and text in photos (OCR) with a small
add-on of its own: one container, `ml/`, in the `ml` compose profile. Immich installs don't need it (Immich has
its own machine learning).

```sh
COMPOSE_PROFILES=ml docker compose up -d      # the app and the add-on
```

With the `ml` profile Photos finds the add-on by itself (`http://pocket-photos-ml:3003`); elsewhere set `ML_URL`
(and `ML_TOKEN` when the add-on was started with one). The first start fetches the models, about 600 MB, into the
`ml-models` volume; after that it runs offline. Plan for about 1.5 GB of memory while it works (`ML_MEMORY`,
default limit 2 GB); a model not used for 5 minutes is let go (`ML_MODEL_TTL`), so an idle add-on holds about
100 MB, and the next photo or search loads it again in a second or two.

Each part is switched on by itself, twice over:

- in **Settings → Your photo library → Smart search, faces and text** (admins), for the whole install;
- in the add-on with `ML_FEATURES` (`embed,faces,ocr` by default): leave one out and it is never loaded.

Photos keeps working without the add-on. Browsing never calls it; search falls back to the metadata search
(file names, places, albums, camera, description, people's names) when smart search is off or the add-on is
away, and the work it does waits for it.

## What runs

| Part | Model | Licence | Size |
|---|---|---|---|
| Smart search (`/embed`) | CLIP ViT-B/32 (OpenAI), the ONNX export by Xenova | MIT | 600 MB, 512 numbers per photo |
| Faces (`/faces`) | Selectable in Settings: **Fast & light** — YuNet + SFace (MIT, Apache-2.0; 37 MB, 128-dim) or **High accuracy** — `buffalo_l` SCRFD-10G + ArcFace `w600k_r50` (182 MB, 512-dim, Immich's default, fetched on demand). Both run on Intel GPU via OpenVINO. |
| Text in photos (`/ocr`) | PP-OCRv3 through RapidOCR (Latin letters without č/ć/š/ž/đ come out without the marks) | Apache-2.0 | in the image |
| Searching in other languages (`/embed`, `"language": "multilingual"`) | clip-ViT-B-32-multilingual-v1 (sentence-transformers): a multilingual DistilBERT made to land where CLIP's English words land | Apache-2.0 | 540 MB, fetched at the first search in it |

The models are fetched at pinned revisions and checked against their SHA-256 (`ml/server.py`); a different
model gets a different name, and Photos then reads the library again with it.

The add-on reads the 1440 px preview Photos already made of every photo and video (upright, so face boxes are
fractions of the upright picture) and keeps nothing. Everything it answers is kept in Photos' SQLite
(migration 0007): `native_embeddings` (a vector per photo), `native_faces` (vector, model, score per face),
`native_ocr` (FTS5) and `native_ml` (what was read, with which model). A backup that leaves these out loses only
time: the catch-up reads the library again.

## Smart search

`POST /api/v1/photos/search` with `match: "smart"`: the words become a vector (`/embed` with text, the last 64
kept), compared with every photo's vector held in memory as int8 with a scale each (about 9 MB for 18,000
photos), by a plain loop: no vector extension, no CGO.

CLIP's raw scores sit close together and some pictures score high for any words, so a photo's score is its
match with the words minus its match with words that say nothing ("a photo", "a picture", …). Only photos at
**+0.015** and up count: on 1,500 real photos a search for "dog" kept the dogs, and a search for something
that isn't there ("a giraffe") kept 3 photos instead of the whole library. Only the photos the query lets
through are ranked: the person's own (or, in an album, the album's, a shared one too) with the query's other
filters (year, person, place, kind) applied first in SQLite, then the best 1,000 of those shown best match
first (not grouped by date). Ranking the whole install first and filtering after (before 0.21.0) let a big
library push a small one's matches out of the 1,000: someone with 1,200 photos of dogs left another person's
dog unfound, and the same happened to a year or an album asked for. Photos whose file name, place, album,
camera, description or people match the words follow after them, with the same filters. When smart search
can't be used the same request is the metadata search.

Each vector in memory knows its photo's owner, and a photo deleted for good leaves the index at once (its
faces leave the owner's face set too): memory doesn't keep what the catalog no longer has.

**Other languages.** Settings → Search language → *Many languages* reads the words with a second text model
that puts 50+ languages (Serbian, Croatian, German…) in the same place as CLIP's English: the photos' vectors
stay as they are, nothing is read again. It is fetched (540 MB) when the setting is chosen; until it is there
searches answer from the metadata search (the add-on says `503 loading`, which isn't the add-on being down).
On the fixture library "vodopad", "bicikl", "šator", "snijeg" found the waterfalls, the bicycle, the tent and
the snow, and "žirafa" nothing; English is a little sharper ("dog" +0.038 against +0.022). Words that are
also words in other languages ("pas", "more") are weak.

## Duplicates

Photos that look the same: the same picture saved twice, sent back over a chat, made smaller. They come from
smart search's picture vectors, so they need no model of their own (switching smart search off but duplicates
on still reads the pictures). When a photo's vector is made it is compared with the owner's other photos;
two at **0.98** (cosine) or closer go into a group (`native_duplicates`). A copy made 80 % smaller and saved
again measured 0.989 and 0.995 against its original (Immich's default of 0.99 misses the first); two different
photos of the fixture library 0.945 at most. Photos of one stack and the parts of a Live Photo are never
duplicates, and nobody's photos are compared with someone else's.

**Duplicates** (under More) shows each group side by side, biggest picture first and ticked to keep:
keep some and the rest go to Recently deleted, or *Not duplicates: keep all*. A group done isn't shown again;
the photos checked are marked in `native_ml` (kind `duplicates`, with the setting), and changing the setting
checks the whole library again (groups kept come back). Photos already read when duplicates are switched on
are checked in the background. With Immich the same page shows Immich's own duplicate detection
(`GET /duplicates`, `POST /duplicates/resolve`).

**A whole library at once.** A new photo is compared with the owner's other photos in memory (about 60 ms at
100,000 photos). When a person has 1,000 photos or more waiting (moved in, duplicates switched on, the setting
changed), the scan instead compares every pair of their photos once, in whole numbers (the int8 vectors), on
half the cores, and gives up on a pair as soon as the numbers left can't bring it to the line
(Cauchy–Schwarz); every pair found is checked against the full vectors before it is grouped, and the photos
with nothing near are marked checked 500 at a time. It is exact: it groups the same photos as checking photo
by photo (tested).

Measured 2026-12-07 on this box (i5-10500T, 12 threads) with a synthetic library shaped like CLIP's (512
numbers, two photos at random 0.44 alike, 1 % copies, 1 % bursts):
`POCKET_DUP_BENCH=100000 go test -run TestDupBenchmark -v ./internal/library/native/`

| 100,000 photos | Time | Pairs found |
|---|---|---|
| Photo by photo (before 0.21.0, one core) | 1 h 41 min (61 ms a photo) | all |
| Every pair once (12 threads) | 77 s | 4,348 (all) |
| Every pair once (6 threads, what the scan uses) | 92 s | 4,348 (all) |
| Random-hyperplane index (LSH), 16 bits × 24 tables, one core | 30 s | 98.97 % |
| LSH, 20 bits × 32 tables, one core | 47 s | 98.71 % |

The index was tried and not kept: it misses about 1 in 100 pairs (copies that land on opposite sides of a
plane in every table), and a photo it misses is never offered again. The index's memory is 52 MB at 100,000
photos; the scan copies a person's part of it while it runs.

## Faces

A photo's faces job does two things:

1. **The people moved in.** A library moved in from Immich brings each person's name and face boxes, but not
   Immich's face vectors (another model). The add-on reads every moved box again (it finds the face in the
   area around the box to align it by the eyes, nose and mouth; else it reads the box as it is). That gives
   every person moved in a reference in this library's own model. The catch-up queues photos with moved faces
   first.
2. **New faces.** Every face the add-on finds that isn't over a known box (IoU ≥ 0.4) goes to the person whose
   faces, taken together, it is closest to: each person is the **centroid** of their faces (the sum of their
   unit vectors, made unit length; faces put on them by hand count, faces still waiting don't), and the face
   goes to the closest centroid when it is at least **0.45** (cosine). Otherwise it waits with the other
   unknown faces; when three or more are alike (0.45, face to face) they become a new, unnamed person. While
   moved faces still wait to be read, new faces wait too (`pending`), so they land on the people moved in
   rather than on new people of their own.

   Up to 0.22.0 a face went to the person owning the single closest face. That let people drift: a new face
   only had to be near *one* of someone's faces, and once on them it pulled in faces near itself, so whole
   groups of someone else could end on a person one face at a time. A centroid doesn't move much for one
   face. The centroids are summed in memory from the face set at the start of a pass and updated as the pass
   puts faces on people; a merge or a face moved by hand makes the set be read again, and the centroids with
   it.

People can be named, hidden (`PATCH /api/v1/photos/people/{id}` `{"name"}`, `{"hidden"}`, `{"birth_date"}`)
and merged (`POST /api/v1/photos/people/{id}/merge` `{"ids": [...]}`: their faces go to `{id}`, which takes a
name from them when it has none). Both drivers do this: on Immich it is `PUT /people/{id}` and
`POST /people/{id}/merge`. A person's face picture is cut from the preview (the face chosen, else the biggest).

### How the 0.45 was chosen

Scores against a centroid run on another scale than scores against a single face, so the number was measured
again for centroids (2026-12-08, `TestRealFaceMatchCalibration`, build tag `mlreal`). On the owner's library:
567 photos, 1,204 faces of 85 people Immich had grouped (4 named, with 244, 229, 200 and 23 faces; 81 unnamed)
and 95 faces Immich left on nobody, each read by the add-on from Immich's own boxes. A third of every person's
faces is held out.

Held-out faces of the named people score a median 0.75 against their own centroid (0.79 against their own
closest face), and at most 0.40 against another named person's centroid (0.45 against another's closest face;
99th percentile 0.37 and 0.41). A centroid's weak spot is someone whose looks changed a lot (a child
photographed from a baby up): the lowest 5 % of one named person's held-out faces score 0.07 or less against
her centroid, against 0.45 or less to her closest face. Such faces are left on nobody more often now.

**As the faces job sees them** (the named people moved in, the other 738 faces coming one at a time in a
shuffled order, matched or grouped into new people of 3 alike faces at the same number):

| Rule | Named people's 230 held-out faces | Others' faces on a named person (of 413) | Faces in new people that are someone else's |
|---|---|---|---|
| Closest face ≥ 0.40 (the old *Looser*) | 226 right, 0 wrong, 4 not on them | 111 | 36 of 230 |
| Closest face ≥ 0.45 (the old default) | 224 right, 0 wrong, 6 not on them | 61 | 15 of 268 |
| Closest face ≥ 0.50 | 219 right, 0 wrong, 11 not on them | 30 | 14 of 285 |
| Centroid ≥ 0.35 | 218 right, **1 wrong**, 11 not on them | 21 | 57 of 335 (grouping at 0.40) |
| Centroid ≥ 0.40 (*Looser*) | 215 right, 0 wrong, 15 not on them | 12 | 45 of 338 |
| **Centroid ≥ 0.45 (default)** | **211 right, 0 wrong, 19 not on them** | **9** | **17 of 320** |
| Centroid ≥ 0.50 | 200 right, 0 wrong, 30 not on them | 5 | 16 of 313 |
| Centroid ≥ 0.55 (*Stricter*) | 194 right, 0 wrong, 36 not on them | 4 | 9 of 290 |

"Not on them": on nobody or in a new person, to be merged. The old rule's 61 were mostly drift: two whole
groups Immich had kept apart from one named person (26 and 21 faces) went onto him one face at a time; matched
against the moved-in faces only, the same rule pulled 24. Centroids pulled 9 both ways, 6 of them baby faces in
groups Immich had kept apart from a named child, who look like that child as a baby (babies are hard to tell
apart by eye, so these may be right).

Matched against the moved-in faces only, with all 85 people as references (334 held-out faces): closest face
≥ 0.45 321 right, 1 wrong; centroid ≥ 0.45 303 right, 4 wrong. The one both rules share is a baby face going
to the named child; the other three go to a person with a single face whom Immich had split off, by the look
of them, the same person. A person with one face is their own centroid, so they score face to face against a
big person's averaged centroid.

Grouping unknown faces at the same number as matching was best: with matching at 0.45, grouping at 0.40 put 40
of 337 faces in new people of someone else, at 0.45 17, at 0.55 14 (fewer new people). Two rules in between
were tried and landed on the same line as centroids, no better, so the simpler one was kept: the closest face
when it is also 0.40 to that person's centroid (215 right, 0 wrong, 13 others on a named person), and the mean
of a person's three closest faces at 0.50 (213 right, 0 wrong, 11 others).

```sh
scripts/ml-faces-set.sh immich_postgres 200 > faces-big.tsv
PPML_URL=http://127.0.0.1:3003 PPML_SET=faces-big.tsv PPML_ROOT=/path/to/immich/upload PPML_VECS=/tmp/faces.vecs \
  go test -tags mlreal -run TestRealFaceMatchCalibration -v ./internal/library/native/
```

(`PPML_VECS` keeps the vectors read, so a second run needs no add-on.) The closest-face rule's 0.45 was chosen
the same way on 2026-12-07 (866 faces of 16 people, matched against the moved-in faces only: 57 right, 0
wrong, 4 on nobody, 3 of 663 others pulled).

### The test batch (`make test-ml`)

`TestRealFacesLandOnMovedPeople` (build tag `mlreal`) builds a library from real photos: two thirds come
"moved in" with their Immich face boxes and people, one third is uploaded fresh without faces. With the real
add-on it checks that every face of a named person in the test batch lands on that person or on nobody, never
on someone else, and counts the faces of other people that land on a named person. The owner's run (109
photos, 34 in the test batch, 29 people): with centroids (2026-12-08) **40 right, 0 wrong**, 1 on nobody, 2
the add-on didn't find, 0 faces of others on a named person; pictures and ML in 2m14s on the home server's
CPU. With the closest face it was the same 40, 0, 1 and 2 (2026-12-07, and again 2026-12-08 before the
change): the batch is too small to tell the rules apart, the drift shows when hundreds of faces come one by
one (above).

```sh
make test-ml PPML_URL=http://127.0.0.1:3003 PPML_SET=faces.tsv PPML_ROOT=/path/to/immich/upload
```

`faces.tsv` comes from Immich's database, read-only: `scripts/ml-faces-set.sh immich_postgres 30 > faces.tsv`
(asset, preview path, person name or `#group`, box as fractions; `PPML_ROOT` is where Immich's `/data` is on
this machine).

## Faces by hand

In the viewer's details, **People** shows who is on the photo; **Edit faces** opens the photo with every face
boxed. Each face can be put on someone else, on a new person, on nobody (the Pocket library only: Immich keeps
every face on someone), taken away as *Not a face*, or made the person's picture. **Add a face it missed**
draws a box. A face changed by hand (`native_faces.manual`) is never moved by the faces job again and never
grouped into a new person; *Not a face* keeps the box (`native_face_rejects`) so the face isn't found there
again; a face drawn by hand is read by the add-on (the photo's faces job runs again) and then helps recognise
that person. A person the faces job made, with no name, goes when their last face is moved away. With Immich
the same dialog uses Immich's faces (`/faces`, `/people`, `featureFaceAssetId`).

## Text in photos

Images only. The text is kept in an FTS5 table; `match: "ocr"` searches it (every word as a prefix, accents
ignored).

## Catch-up ("scan missing")

A photo's ML work is queued when its pictures are made. The catch-up queues every photo a switched-on part
hasn't read with its current model: at start, every minute while the add-on answers (so after an outage, a
feature switched on late, a library just moved in, or a new model), and from **Scan for missing** in Settings.
Failed photos (5 tries) are tried again once a day and by **Scan for missing and failed**.

## When the add-on is away

| | Off / not installed | Down for now |
|---|---|---|
| Features (`/api/v1/photos/features`) | `needs_addon`, with the reason | `unavailable` ("temporarily unavailable") |
| Search | metadata search | metadata search |
| Browsing, albums, People, person pages, face pictures | work | work |
| ML jobs | not queued | wait (not counted as tries), run when it is back |

Tested on a native install with no Immich: the add-on stopped while the app ran, features went
`unavailable`, a smart search for a person's name answered from the metadata search, timeline, People and face
pictures answered, a photo uploaded meanwhile waited (queued, nothing failed) and was read within a minute of
the add-on starting again.

## Settings

In **Settings → Your photo library** (admins), besides switching each part on:

| Setting | Default | |
|---|---|---|
| Search language | English | *Many languages*: the multilingual text model above |
| Smart search results | Balanced (+0.015) | *More results* +0.008, *Only clear matches* +0.025 |
| Recognising faces | Balanced (0.45) | *Looser* 0.40, *Stricter* 0.55: how alike a face is to someone's faces taken together (their centroid) to go on them, and unknown faces to each other to make a new person |
| New person from | 3 alike faces | 2–10 |
| Duplicates | Nearly identical (0.98) | *Very alike* 0.96 (shots a second apart too), *Identical* 0.995 |

Face settings apply to faces found from then on; **Group again** puts the faces on nobody (not those put there
by hand) through the matching again with them. The settings are kept as JSON in the KV store (`ml:switches`);
`PUT /api/v1/library/ml` takes `search_language`, `search_cutoff`, `face_match`, `face_min_group`,
`duplicate_match` besides the switches, and `POST /api/v1/library/ml/regroup` groups the faces again.

**On an Intel GPU.** The `-openvino` image (`ghcr.io/…/pocket-homelab-photos-ml:latest-openvino`, amd64) has
OpenVINO's onnxruntime; with `/dev/dri` passed in (`docker-compose.gpu.yml`, `RENDER_GID` = the group of
`/dev/dri/renderD128`) both smart search (CLIP) and faces (YuNet + SFace) run on the GPU (`ML_DEVICE=auto`, the
default, uses it when it is there; `cpu` never; `gpu` says so in the log when it can't). Text (OCR) stays on the CPU.
Measured on an i5-10500T (UHD 630): identical vectors (cosine 0.999999 against CPU for both CLIP and SFace), YuNet
face detection drops from ~56 ms CPU to ~11 ms on the GPU, leaving CPU cores free for thumbnails and video.

| Variable | Default | |
|---|---|---|
| `ML_URL` | with the `ml` profile `http://pocket-photos-ml:3003`, else none | the add-on |
| `ML_TOKEN` | – | sent as `Bearer`, when the add-on has `ML_TOKEN` |
| `ML_FEATURES` (add-on) | `embed,faces,ocr` | what it loads |
| `ML_THREADS` (add-on) | 0 (onnxruntime chooses) | CPU threads per model |
| `ML_MODEL_TTL` (add-on) | 300 | seconds unused before a model gives its memory back (0: never) |
| `ML_DEVICE` (add-on) | `auto` | `auto`, `cpu` or `gpu` (the `-openvino` image) |
| `ML_IMAGE` (compose) | `…-ml:latest` | the add-on's image (`…-ml:latest-openvino` for the GPU) |
| `ML_MEMORY` (compose) | `2g` | the add-on's memory limit |
| `ML_MODEL_DIR` (compose) | the `ml-models` volume | where the models are kept (a folder user 1000 can write) |
