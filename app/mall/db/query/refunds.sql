-- name: CreateOrderRefund :one
INSERT INTO order_refunds (
  payment_id,
  order_id,
  user_id,
  out_refund_no,
  total_amount_minor,
  refund_amount_minor,
  currency,
  reason,
  purpose,
  status
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending')
RETURNING *;

-- name: GetOrderRefundByPaymentID :one
SELECT *
FROM order_refunds
WHERE payment_id = $1
FOR UPDATE;

-- name: RecordOrderRefundError :one
UPDATE order_refunds
SET status = CASE
      WHEN sqlc.arg(definitive)::boolean THEN 'failed'
      ELSE status
    END,
    last_error = sqlc.arg(last_error),
    updated_at = CURRENT_TIMESTAMP
WHERE id = sqlc.arg(id)
  AND status = 'pending'
RETURNING *;

-- name: MarkOrderRefundSuccess :one
UPDATE order_refunds
SET status = 'success',
    last_error = '',
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND payment_id = $2
RETURNING *;

-- name: ConfirmPaymentRefunded :one
UPDATE payments
SET status = 'refunded',
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status IN ('success', 'refunded')
RETURNING *;

-- name: ListStalePendingRefunds :many
-- Ordering by (updated_at, id) is stable, and failed retries bump updated_at
-- (RecordOrderRefundError), so persistently failing records rotate to the
-- back of the sweep instead of starving later recoverable refunds.
SELECT *
FROM order_refunds
WHERE status = 'pending'
  AND updated_at < now() - make_interval(secs => sqlc.arg(older_than_seconds)::double precision)
ORDER BY updated_at, id
LIMIT sqlc.arg(limit_rows);

-- name: RetryOrderRefund :one
UPDATE order_refunds
SET status = 'pending',
    last_error = '',
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status = 'failed'
RETURNING *;
