-- name: CreateEvent :one
INSERT INTO events (
  name,
  status,
  start_at,
  end_at,
  cover_image,
  media_assets,
  description
)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id, name, event_phase(status, start_at, end_at)::smallint AS status,
  start_at, end_at, cover_image, media_assets, description, created_at, updated_at, deleted_at;

-- name: GetEvent :one
SELECT * FROM scheduled_events
WHERE id = $1;

-- name: ListEvents :many
SELECT * FROM scheduled_events
ORDER BY start_at, id
LIMIT $1 OFFSET $2;

-- name: ListEventsByStatus :many
SELECT * FROM scheduled_events
WHERE status = $1
ORDER BY start_at, id
LIMIT $2 OFFSET $3;

-- name: ListUpcomingEvents :many
SELECT * FROM scheduled_events
WHERE status = 0
ORDER BY start_at, id
LIMIT $1 OFFSET $2;

-- name: UpdateEvent :one
UPDATE events
SET name = $2,
    status = CASE WHEN (start_at, end_at) IS DISTINCT FROM ($3, $4) THEN 0 ELSE status END,
    start_at = $3,
    end_at = $4,
    cover_image = $5,
    media_assets = $6,
    description = $7,
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND deleted_at IS NULL
RETURNING id, name, event_phase(status, start_at, end_at)::smallint AS status,
  start_at, end_at, cover_image, media_assets, description, created_at, updated_at, deleted_at;

-- name: UpdateEventStatus :one
UPDATE events
SET status = $2, updated_at = statement_timestamp()
WHERE id = $1 AND deleted_at IS NULL
  AND $2 >= event_phase(0::smallint, start_at, end_at)
RETURNING *;

-- name: SoftDeleteEvent :exec
UPDATE events
SET deleted_at = CURRENT_TIMESTAMP
WHERE id = $1;
