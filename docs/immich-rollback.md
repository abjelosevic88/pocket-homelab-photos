# Rolling an Immich update back

Immich migrates its database forward when a new release starts and can't migrate it back. So rolling back is
never "start the old image again": the database has to go back to a copy taken with the old release, together
with the media as they were at that moment, and the old images with them. Those three are a **matched pair**
(database + media) **and their images**.

`immich-pin-guard` (in `docker-compose.yml`) makes the wrong way fail safely: started on a database that a newer
Immich has opened, it refuses to start the older Immich and says why.

This recipe is rehearsed on a test install by `scripts/immich-live/rehearse-rollback.sh` (see the end), and the
owner's updater (`~/container-autoupdate/immich-gate.sh`) does steps 1, 2 and 4 by itself around every update.

The commands use the owner's install (`~/pocket-photos`: containers `immich_server`, `immich_postgres`, database
user `postgres`, media in `UPLOAD_LOCATION`). For the shipped compose file, the containers are
`pocket-photos-immich` and `pocket-photos-immich-db`, and the media folder is `PHOTOS_FOLDER`.

## 1. Before an update: take the matched backup

Immich must not write while the pair is taken, so stop it first (Pocket Photos keeps running and shows that the
library is unavailable for a minute).

```sh
cd ~/pocket-photos
docker compose stop immich-server immich-machine-learning
stamp=$(date +%Y%m%d-%H%M%S)
docker exec immich_postgres pg_dumpall --clean --if-exists -U postgres | gzip > ~/backups/immich-upgrades/immich-$stamp.sql.gz
grep -E '^IMMICH_(VERSION|SERVER_IMAGE|ML_IMAGE)=' .env > ~/backups/immich-upgrades/images-$stamp.env
```

The media half of the pair:

- **For an update** the dump alone is enough. Immich never changes or deletes an original when it upgrades; it
  only adds files (new thumbnails, encoded videos) and keeps uploading. After a rollback, files written after the
  dump stay on disk without a database row, so Immich doesn't show them. Upload them again from the phone (the
  Immich app sends what the server doesn't have) or from the files themselves; then delete the leftovers.
- **For a full restore** (a lost disk, a broken library) take the media at the same moment as the dump: a
  snapshot or copy of `UPLOAD_LOCATION` while Immich is stopped. On the owner's server Pocket Backups' nightly job
  backs up the dump of `immich_postgres` and `~/media/photos` in the same run (04:15); restore both from the same
  snapshot.

Keep the dump: `immich-gate.sh` keeps the last three in `~/backups/immich-upgrades`.

## 2. Update

Put the new release's exact images in `.env` (`IMMICH_VERSION`, `IMMICH_SERVER_IMAGE`, `IMMICH_ML_IMAGE`), then:

```sh
docker compose up -d immich-server immich-machine-learning
curl -s http://127.0.0.1:8145/api/server/version
docker inspect -f '{{.State.Health.Status}} {{.RestartCount}}' immich_server   # healthy 0
```

## 3. Something is wrong: roll back

```sh
cd ~/pocket-photos
docker compose stop immich-server immich-machine-learning

# the database, from the dump of step 1 (the sed lets Immich's vector types restore; it is Immich's own advice)
gunzip -c ~/backups/immich-upgrades/immich-<stamp>.sql.gz \
  | sed "s/SELECT pg_catalog.set_config('search_path', '', false);/SELECT pg_catalog.set_config('search_path', 'public, pg_catalog', true);/g" \
  | docker exec -i immich_postgres psql -X -q -U postgres -d postgres

# the images that made the dump: copy the three lines from images-<stamp>.env back into .env
# (full restore only: put the media snapshot of step 1 back into UPLOAD_LOCATION now)

docker compose up -d immich-server immich-machine-learning
curl -s http://127.0.0.1:8145/api/server/version    # the old version again
```

`psql` prints two harmless errors (`current user cannot be dropped`, `role "postgres" already exists`); anything
else needs a look. If `docker compose up` fails with *immich-pin-guard: REFUSED*, the database is still the
migrated one: the restore didn't run, or `.env` names a different release than the dump.

## 4. Check

- `curl -s http://127.0.0.1:8145/api/server/version` is the old release, and `docker exec immich_postgres psql -U
  postgres -d immich -Atc 'SELECT version FROM version_history'` ends with it.
- Pocket Photos opens the library; the photo count on its home page matches what it was.
- Photos uploaded between the dump and the rollback: see step 1 (untracked files).
- Put the failed release on hold so the updater doesn't try again: add `pocket-photos-immich:<version>` to
  `~/container-autoupdate/immich-hold` (the gate does this itself when it rolls back).

## Rehearsal

`scripts/immich-live/rehearse-rollback.sh [FROM_SERVER FROM_ML TO_SERVER TO_ML]` (default 3.4.1 → the pin) does
all of the above on a throwaway install from the shipped compose file:

1. a library filled at FROM by the contract run (two people, photos, a video, albums, shared links, memories…);
2. the matched backup: Immich stopped, `pg_dumpall` dump, media archive, the exact images;
3. the upgrade to TO, and a photo uploaded after the backup;
4. starting FROM's images on the migrated database: `immich-pin-guard` must refuse;
5. the rollback: the database and the media restored as a pair, FROM's images started;
6. checks: Immich answers as FROM, the version history, asset and album counts are the backup's, the photo
   uploaded after the backup is gone, every original is byte-identical (sha256), every read of the contract
   passes again, and Pocket Photos' own live test passes.

It writes a short report to `~/.local/state/pocket-photos-immich/rehearsal-<date>.md`.

### Last rehearsal

2026-12-06, on the server's test install (Immich 3.4.1 → 3.4.2 → 3.4.1): passed.

- library filled at 3.4.1 (5 assets, 1 album, two people); matched backup: 18 MB dump, media archive, images
- upgraded to 3.4.2 (version history 3.4.1, 3.4.2); a new photo uploaded after the backup
- `immich-pin-guard` refused 3.4.1 on the migrated library: *REFUSED. Immich 3.4.1 is pinned, but this library was
  already opened by Immich 3.4.2.*
- after the rollback: Immich 3.4.1, history 3.4.1, 5 assets and 1 album as backed up, the post-backup photo gone,
  every original identical (sha256); the contract re-check and Pocket Photos' own live test passed
