-- name: CreateOrderItem :one
INSERT INTO order_items (
  order_id,
  product_id,
  quantity,
  unit_price_minor,
  product_name_snapshot,
  cover_image_snapshot,
  cover_media_id
)
VALUES ($1, $2, $3, $4, $5, $6,
        (SELECT media_id FROM product_images WHERE product_id = $2 AND slot = 0))
RETURNING *;

-- name: ListOrderItems :many
SELECT *
FROM order_items
WHERE order_id = $1;

-- name: RestoreOrderItemStock :exec
-- Only update rows yielded by the ordered locking scan. Cancellation, expiry
-- and refund restoration all take product locks in the same order as checkout.
WITH locked_items AS MATERIALIZED (
    SELECT p.id, oi.quantity
    FROM order_items oi
    JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = $1
    ORDER BY p.id
    FOR UPDATE OF p
)
UPDATE products p
SET stock = p.stock + locked_items.quantity,
    updated_at = CURRENT_TIMESTAMP
FROM locked_items
WHERE p.id = locked_items.id;

-- name: ListOrderItemsByOrderIDs :many
SELECT * FROM order_items WHERE order_id=ANY($1::bigint[])
ORDER BY order_id, id;

-- name: ListOrderProductCacheTargets :many
SELECT DISTINCT p.category_id FROM products p
JOIN order_items oi ON oi.product_id = p.id WHERE oi.order_id = $1;

-- name: GetRestorableProductStock :one
-- Call AFTER locking the product, in a separate READ COMMITTED statement.
-- Checkout and stock restoration both hold that product lock until commit.
-- Read orders without row locks to avoid reversing their order -> product order.
-- Only these states can still return stock; shipped/completed orders cannot be
-- cancelled/refunded, and duplicate/late payment refunds do not restore stock.
SELECT COALESCE(SUM(oi.quantity), 0)::bigint AS reserved
FROM order_items oi
JOIN orders o ON o.id = oi.order_id
WHERE oi.product_id = $1
  AND o.status IN ('pending_payment', 'cancelling', 'paid');

-- name: ListOrderCoverObjects :many
-- Only order-bound private objects, never arbitrary product JSON locators.
SELECT DISTINCT m.id, m.provider, m.bucket_name, m.object_key
FROM order_items oi
JOIN media_assets m ON m.id = oi.cover_media_id
WHERE oi.order_id = ANY($1::bigint[]) AND m.status = 'ready';
