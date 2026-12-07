#!/usr/bin/env bash
# Exports a test set for `make test-ml` (docs/ml.md) from an Immich 3.x database:
# up to N photos per named person, with every face box on them.
#   scripts/ml-faces-set.sh [postgres container] [photos per person] > faces.tsv
# Read-only: one SELECT.
set -euo pipefail
pg=${1:-immich_postgres}
n=${2:-30}
docker exec -i "$pg" psql -U postgres immich -XAt -F $'\t' -v n="$n" <<'SQL'
with named as (select p."personGroupId" g, p.name, p."ownerId" o from person p where p.name <> '' and not p."isHidden"),
pick as (
  select a.id aid, n.name, row_number() over (partition by n.name order by md5(a.id::text)) rn
  from asset a join asset_face f on f."assetId" = a.id join named n on n.g = f."personGroupId" and n.o = f."ownerId"
  where a."deletedAt" is null and f."deletedAt" is null and f."imageWidth" > 0 and a.type = 'IMAGE'
  group by a.id, n.name),
chosen as (select distinct aid from pick where rn <= :n)
select a.id, af.path, coalesce(nullif(p.name, ''), '#' || left(f."personGroupId"::text, 8)),
  f."boundingBoxX1"::float / f."imageWidth", f."boundingBoxY1"::float / f."imageHeight",
  f."boundingBoxX2"::float / f."imageWidth", f."boundingBoxY2"::float / f."imageHeight"
from chosen c join asset a on a.id = c.aid join asset_file af on af."assetId" = a.id and af.type = 'preview'
join asset_face f on f."assetId" = a.id and f."deletedAt" is null and f."imageWidth" > 0
left join person p on p."personGroupId" = f."personGroupId" and p."ownerId" = f."ownerId";
SQL
