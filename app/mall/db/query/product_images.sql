-- name: GetProductImageCandidates :many
-- Recheck binding predicates after locking the requested media rows, so a
-- competing bind (including to a post) or cleanup cannot pass stale checks.
SELECT m.*
FROM media_assets m
LEFT JOIN product_images i ON i.media_id = m.id
WHERE m.id = ANY(sqlc.arg(ids)::bigint[])
  AND m.owner_id = sqlc.arg(merchant_id)
  AND m.status = 'ready'
  AND (i.product_id = sqlc.arg(product_id)
       OR (i.media_id IS NULL AND m.expires_at > clock_timestamp()))
  AND NOT EXISTS (SELECT 1 FROM post_images p WHERE p.media_id = m.id);

-- name: HasProductMediaBinding :one
SELECT EXISTS (SELECT 1 FROM product_images WHERE media_id = $1)::boolean;

-- name: BindProductImage :exec
INSERT INTO product_images (product_id, media_id, slot)
VALUES ($1, $2, $3);

-- name: UnbindProductImages :exec
DELETE FROM product_images WHERE product_id = $1;
