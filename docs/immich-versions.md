# Immich versions

Pocket Photos talks to Immich over its HTTP API. An Immich release can change that API, so Pocket Photos pins
the Immich it brings and tests every release before the bundled Immich moves to it.

## What this release was tested with

| | Immich |
| --- | --- |
| Bundled Immich (`docker-compose.yml`, `immich` profile) | **3.4.2**, by image digest |
| An Immich you already run | **3.4.2** to **3.4.2** |

The same numbers are in [`internal/immichpin/pin.json`](../internal/immichpin/pin.json), and a running Pocket
Photos publishes them in `GET /api/v1/auth/status` (`immich.tested_min`, `immich.tested_max`, `immich.bundled`).

## The bundled Immich is pinned

- `docker-compose.yml` names every Immich image by tag **and digest**
  (`ghcr.io/immich-app/immich-server:v3.4.2@sha256:…`). A re-tagged or new upstream release can't reach you through
  a pull; a newer Pocket Photos brings a newer pin.
- `immich-pin-guard` runs before every start of Immich. It reads the version that last opened your library
  (Immich's `version_history`) and refuses to start an older Immich, because Immich moves its database forward
  and can't move it back. It also refuses a floating tag (`release`, `v3`) on a library that has been opened.
- A test keeps `docker-compose.yml` and `pin.json` the same, and the guard script is tested with every pin it
  could meet (`internal/immichpin`).

If you set `IMMICH_SERVER_IMAGE` / `IMMICH_ML_IMAGE` yourself, you leave the tested path; the guard still
protects the library from an older Immich.

## An Immich you already run

Pocket Photos asks your Immich for its version (`GET /api/server/version`) when you connect and when the app
loads. A version outside the tested range gets a banner: *"Immich X hasn't been tested with this Pocket Photos"*.
Nothing is blocked; most releases keep working. If something looks wrong, check for a newer Pocket Photos.

## How Immich is tested

The contract is [`internal/immichcontract`](../internal/immichcontract/spec.go): every call Pocket Photos and the
apps linked to it make, in the order a fresh library sees them, with the answer fields Pocket reads. It covers the
16 route groups the proxy lets through (`internal/server/immich.go`) and the calls outside it: bundled account
setup, the scan catch-up, imports, reverse geocoding, records, Core tools, On this day, permissions between two
people, media byte ranges and redirects.

| When | What |
| --- | --- |
| Every `go test` | The recordings of 3.4.2 (`internal/immichcontract/testdata/3.4.2`) still have every field Pocket reads; the proxy's route groups and the contract match; Pocket's own code (bundled setup, scans, uploads, search, records, place names, the proxy, the version banner) runs against the recorded answers. |
| Nightly | A fresh Immich at the pin (and at both ends of the tested range) from the shipped compose file: the contract live, then Pocket Photos' own code live. |
| A new Immich release (the candidate) | The same against a fresh Immich at the candidate, plus an **upgrade**: a library filled at the running version, upgraded the way an install would be (guard included), then every read checked again and the counts compared. |

Run them by hand (Docker, Go and jq):

```sh
scripts/immich-live/run.sh contract                      # the pin
scripts/immich-live/run.sh contract SERVER_IMAGE ML_IMAGE   # any release
scripts/immich-live/run.sh upgrade FROM_SERVER FROM_ML TO_SERVER TO_ML
scripts/immich-live/run.sh record                        # re-record testdata at the pin
scripts/immich-live/rehearse-rollback.sh                 # docs/immich-rollback.md on a test install
```

The test Immich listens on `127.0.0.1:18145` (`IMMICH_TEST_PORT`), uses throwaway volumes and keeps its
machine-learning models in the volume `pocket-photos-immichtest-models` between runs.
There is one test stack per machine: hand runs and the rehearsal refuse to start while another run holds it, and
the nightly waits for them (up to 2 hours).

## On the owner's server

- `pocket-photos-immich-nightly.timer` (systemd user unit, 02:30) runs `scripts/immich-live/nightly.sh` from its
  own clone of `main` (`~/.local/share/pocket-photos-immich/src`). Results, with the exact image digests that were
  tested, go to `~/.local/state/pocket-photos-immich/candidates.json`; logs next to it.
- A failure files a Pocket Projects issue (`scripts/immich-live/file-issue.sh`, token and team in
  `~/.config/pocket-photos-immich/projects.env`; queued until a token is there) and sends an Apprise alert.
- `~/container-autoupdate/immich-gate.sh` (run by the daily updater) is the only thing that moves the bundled
  Immich: to the newest candidate that passed in the last 48 hours, never backwards, a new major only after
  `touch ~/container-autoupdate/immich-approve-<version>`. It dumps the database first and rolls database and
  images back together if the new Immich doesn't come up healthy; a failed version goes on hold.
- To try a prerelease or any other version as the candidate:
  `IMMICH_NIGHTLY_CANDIDATE=4.0.0-rc.0 IMMICH_TEST_STATE_DIR=/tmp/try IMMICH_ISSUE_ENV=/nonexistent scripts/immich-live/nightly.sh`
  (a separate state dir keeps it out of the gate; the issue is only queued). The gate never takes a prerelease.
- 4.0.0-rc.0 (2026-12-06): the contract and Pocket Photos' own code pass against a fresh install.

## Moving the pin (a Pocket Photos release)

1. Let the nightly run pass the candidate (or run `run.sh contract` and `run.sh upgrade` with its images).
2. Put its images (with digests) and version in `pin.json` and `docker-compose.yml`; widen `tested_external`.
3. `scripts/immich-live/run.sh record` to record its answers, and keep the older recordings while the range
   still includes them.
4. Never lower the pin.
