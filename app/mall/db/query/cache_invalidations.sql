-- name: LockCacheInvalidations :many
SELECT * FROM cache_invalidations ORDER BY id
LIMIT $1 FOR UPDATE SKIP LOCKED;

-- name: DeleteCacheInvalidations :exec
DELETE FROM cache_invalidations WHERE id = ANY($1::bigint[]);

-- name: PruneExpiredCacheInvalidations :execrows
-- Keep a full day for cached peers during a rollout. This exceeds the longest
-- projection TTL (19 minutes) plus the time allowed for in-flight reads/fills.
WITH expired AS (
  SELECT id FROM cache_invalidations
  WHERE created_at < statement_timestamp() - INTERVAL '24 hours'
  ORDER BY created_at, id
  LIMIT $1 FOR UPDATE SKIP LOCKED
)
DELETE FROM cache_invalidations c USING expired WHERE c.id = expired.id;
