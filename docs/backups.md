# Backing up Pocket Photos

A backup of Pocket Photos is **one point in time**: the catalog says which originals exist, and the copy of the originals must have every one of them, even when photos are added or the trash is emptied while the backup runs.

```sh
docker exec pocket-photos pocket-photos backup-begin > photos-catalog.tar   # catalog + hold
# … copy LIBRARY_DIR (originals/ and derived/) with restic, Pocket Backups, rsync …
docker exec pocket-photos pocket-photos backup-end                           # release the hold
```

- `backup-begin` writes a tar to stdout (or `-o file`): `manifest.json` (every original with its size and SHA-1), `catalog.db` (a consistent SQLite snapshot: catalog, ID map, settings, accounts) and `secret.key`. On the Pocket library it first opens a **hold**: while it is open nothing is removed from disk (trash emptying and permanent deletes wait in `native_deferred_deletes`), so files the snapshot names stay until they are copied. New uploads may land after the snapshot; they are in the next backup. `-hold 12h` is the longest a hold lasts if `backup-end` never comes. `-originals` puts the originals in the same tar and releases the hold itself.
- Sidecars (`.aae`, `.xmp`) kept next to their originals are in the manifest too (`"sidecar": true`, with their photo's ID), so they are copied with the originals and checked by `restore` and `restore-verify` (`"sidecars": n` in its output). Sidecars still waiting for their photo are in `DATA_DIR/inbox-sidecars` (docs/phone-backup.md).
- `backup-end` releases the hold (`-reason` names it; default `backup`); deletions that waited happen then.
- On the Immich drivers the tar is Pocket Photos' own part (accounts, ID map, key); back up Immich's database and media as a matched pair separately.

**Pocket Backups** (0.7.0 and later) does all of this: add a source of the kind *Pocket Photos*, with the container name and the library folder on the host. Its runs call `backup-begin` before the snapshot (the tar goes to the staging folder), read the library folder in place, and call `backup-end` afterwards, also when the snapshot failed.

## Restoring

```sh
pocket-photos restore -from photos-catalog.tar -originals /path/to/restored/library   # an empty install only (-force to overwrite)
pocket-photos restore-verify                                                        # SHA-1 of every original against the catalog
```

`restore` puts the catalog and key in place and checks each original the manifest names; thumbnails and encoded videos are made again by the catch-up job if they are missing.

Rehearsed (`scripts/native-backup-rehearsal.py`): a backup taken while 22 photos were uploaded and 19 permanently deleted restored onto an empty install with all 227 originals matching their checksums.
