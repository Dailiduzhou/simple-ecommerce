package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
)

const (
	OrderStatusPendingPayment = "pending_payment"
	OrderStatusPaid           = "paid"
	OrderStatusShipped        = "shipped"
	OrderStatusCompleted      = "completed"
	OrderStatusCancelling     = "cancelling"
	OrderStatusCancelled      = "cancelled"
	OrderStatusRefunded       = "refunded"
	DefaultCurrency           = "CNY"

	// orderNoAttempts bounds how often CreateOrder retries after an
	// out_trade_no unique-violation before giving up.
	orderNoAttempts = 3

	// MaxOrderItems and MaxOrderItemQuantity bound a single checkout. The whole
	// order is one transaction that locks every product row, so an unbounded
	// item list is a cheap way to hold hundreds of locks.
	MaxOrderItems        = 50
	MaxOrderItemQuantity = 999
)

var (
	ErrOrderNotFound         = errors.NotFound("ORDER_NOT_FOUND", "order not found")
	ErrAddressNotFound       = errors.NotFound("ADDRESS_NOT_FOUND", "shipping address not found")
	ErrProductNotFound       = errors.NotFound("PRODUCT_NOT_FOUND", "product not found")
	ErrInsufficientStock     = errors.Conflict("INSUFFICIENT_STOCK", "insufficient product stock")
	ErrOrderCannotCancel     = errors.Conflict("ORDER_CANNOT_CANCEL", "order cannot be cancelled in its current state")
	ErrOrderHasActivePayment = errors.Conflict("ORDER_HAS_ACTIVE_PAYMENT", "close the active payment before cancelling the order")
	ErrOrderAlreadyPaid      = errors.Conflict("ORDER_ALREADY_PAID", "paid order must use the refund flow")
	// ErrOrderNoCollision is a retryable collision on the unique
	// orders.out_trade_no index. A rollback-safe id generator makes it
	// practically unreachable, but a duplicate must be retried with a fresh
	// number instead of surfacing a 500 to the client.
	ErrOrderNoCollision  = errors.InternalServer("ORDER_NO_COLLISION", "order number already exists")
	ErrOrderInputInvalid = errors.BadRequest("ORDER_INPUT_INVALID", "order items are invalid")
	// ErrOrderMultiMerchant blocks a mixed-merchant cart: one order must have a
	// single collecting merchant, otherwise shipment/refund have no owner.
	ErrOrderMultiMerchant     = errors.BadRequest("ORDER_MULTI_MERCHANT", "all order items must belong to the same merchant; split the cart")
	ErrOrderTooManyItems      = errors.BadRequest("ORDER_TOO_MANY_ITEMS", "order items exceed the per-order limit")
	ErrOrderQuantityInvalid   = errors.BadRequest("ORDER_ITEM_QUANTITY_INVALID", "order item quantity is out of range")
	ErrOrderAmountInvalid     = errors.Conflict("ORDER_AMOUNT_INVALID", "order total must be greater than zero")
	ErrOrderNotExpired        = errors.Conflict("ORDER_NOT_EXPIRED", "order payment window has not expired")
	ErrIdempotencyKeyRequired = errors.BadRequest("IDEMPOTENCY_KEY_REQUIRED", "idempotency_key is required")
	ErrIdempotencyKeyInvalid  = errors.BadRequest("IDEMPOTENCY_KEY_INVALID", "idempotency_key must be 8 to 64 characters")
	ErrIdempotencyKeyConflict = errors.Conflict("IDEMPOTENCY_KEY_CONFLICT", "idempotency_key was already used for a different order request")
	// ErrIdempotencyKeyReused is returned when a replayed idempotency key maps
	// to a cancelled order: returning the dead order would silently swallow the
	// new intent, so the client must mint a fresh key instead.
	ErrIdempotencyKeyReused = errors.Conflict("IDEMPOTENCY_KEY_REUSED", "idempotency_key was already used for a cancelled order; submit again with a new key")
)

type Order struct {
	ID             int64
	UserID         int64
	MerchantID     int64
	AddressID      int64
	PaidPaymentID  int64
	Shipping       *OrderShippingSnapshot
	TotalAmount    int64 // minor units
	Currency       string
	Status         string
	IsCompleted    bool
	Items          []OrderItem
	CreatedAt      time.Time
	UpdatedAt      time.Time
	OutTradeNo     string
	IdempotencyKey string
	RequestHash    string
	ExpiresAt      time.Time
}

type OrderItem struct {
	ProductID    int64
	CategoryID   int64
	ProductName  string
	CoverImage   string
	CoverMediaID int64
	Quantity     int32
	UnitPrice    int64 // minor units
}

type OrderItemInput struct {
	ProductID int64 `json:"product_id"`
	Quantity  int32 `json:"quantity"`
}

type CreateOrderArgs struct {
	UserID         int64
	AddressID      int64
	PaidPaymentID  int64
	OutTradeNo     string
	Currency       string
	Items          []OrderItemInput
	IdempotencyKey string
	RequestHash    string
	PaymentTimeout time.Duration
}

const ExpireOrderJobKind = "expire_order"

type ExpireOrderArgs struct {
	OrderID int64 `json:"order_id" river:"unique"`
}

func (ExpireOrderArgs) Kind() string { return ExpireOrderJobKind }

// ReapExpiredOrdersJobKind periodically re-enqueues expiry for overdue
// pending_payment orders whose expire_order job was lost or discarded.
const ReapExpiredOrdersJobKind = "reap_expired_orders"

type ReapExpiredOrdersArgs struct{}

func (ReapExpiredOrdersArgs) Kind() string { return ReapExpiredOrdersJobKind }

type OrderMQRepo interface {
	EnqueueExpireOrder(context.Context, ExpireOrderArgs, time.Time) (*MQJob, error)
	EnqueueExpireOrderTx(context.Context, ExpireOrderArgs, time.Time) (*MQJob, error)
}

type OrderRepo interface {
	OrderCoverObjects(context.Context, []int64) (map[int64]ObjectRef, error)
	CreateOrder(ctx context.Context, args CreateOrderArgs) (Order, error)
	GetOrder(ctx context.Context, id int64) (Order, error)
	GetOrderByOrderNo(ctx context.Context, orderNo string) (Order, error)
	GetOrderByUser(ctx context.Context, id, userID int64) (Order, error)
	HasOngoingOrders(ctx context.Context, userID int64) (bool, error)
	ListOrderPage(ctx context.Context, req ListOrdersReq) ([]Order, int64, error)
	CancelOrderByUser(ctx context.Context, id, userID int64) error
}

type OrderUsecase interface {
	CreateOrder(ctx context.Context, req *CreateOrderReq) (*Order, error)
	GetOrder(ctx context.Context, id int64, actor Actor) (*Order, error)
	ListOrders(ctx context.Context, actor Actor, req *ListOrdersReq) ([]Order, int64, error)
	CancelOrder(ctx context.Context, id, userID int64) error
}

type orderUsecase struct {
	repo        OrderRepo
	idGen       IDGenerator
	policy      OrderPolicy
	phoneSecret string
	storage     ObjectStorage
	readTTL     time.Duration
	log         *log.Helper
}

type OrderPolicy struct {
	PaymentTimeout time.Duration
}

func NewOrderUsecase(repo OrderRepo, idGen IDGenerator, logger log.Logger) OrderUsecase {
	return NewConfiguredOrderUsecase(repo, idGen, OrderPolicy{}, &conf.Auth{}, nil, MediaPolicy{}, logger)
}

func NewConfiguredOrderUsecase(repo OrderRepo, idGen IDGenerator, policy OrderPolicy, auth *conf.Auth, storage ObjectStorage, media MediaPolicy, logger log.Logger) OrderUsecase {
	if policy.PaymentTimeout <= 0 {
		policy.PaymentTimeout = 30 * time.Minute
	}
	return &orderUsecase{repo: repo, idGen: idGen, policy: policy, phoneSecret: auth.GetPhoneSecret(), storage: storage, readTTL: media.ReadTTL, log: log.NewHelper(logger)}
}

type CreateOrderReq struct {
	UserID         int64
	AddressID      int64
	PaidPaymentID  int64
	Items          []OrderItemInput
	IdempotencyKey string
}

type ListOrdersReq struct {
	UserID     int64
	MerchantID int64
	Ongoing    bool
	Limit      int32
	Offset     int32
}

func (uc *orderUsecase) CreateOrder(ctx context.Context, req *CreateOrderReq) (*Order, error) {
	if req == nil || req.UserID <= 0 || req.AddressID <= 0 || len(req.Items) == 0 {
		return nil, ErrOrderInputInvalid
	}
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.IdempotencyKey == "" {
		return nil, ErrIdempotencyKeyRequired
	}
	if len(req.IdempotencyKey) < 8 || len(req.IdempotencyKey) > 64 {
		return nil, ErrIdempotencyKeyInvalid
	}
	items := append([]OrderItemInput(nil), req.Items...)
	if len(items) > MaxOrderItems {
		return nil, ErrOrderTooManyItems
	}
	seen := make(map[int64]struct{}, len(req.Items))
	for _, item := range items {
		if item.ProductID <= 0 {
			return nil, ErrOrderInputInvalid
		}
		if item.Quantity <= 0 || item.Quantity > MaxOrderItemQuantity {
			return nil, ErrOrderQuantityInvalid
		}
		if _, duplicate := seen[item.ProductID]; duplicate {
			return nil, errors.BadRequest("DUPLICATE_ORDER_ITEM", "duplicate product in order items")
		}
		seen[item.ProductID] = struct{}{}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ProductID < items[j].ProductID })
	if uc.idGen == nil {
		return nil, errors.InternalServer("ORDER_ID_GENERATOR_MISSING", "order number generator is unavailable")
	}
	requestHash, err := hashOrderRequest(req.UserID, req.AddressID, items)
	if err != nil {
		return nil, errors.InternalServer("ORDER_REQUEST_HASH_FAILED", "failed to hash order request")
	}
	orderNo := uc.idGen.GenerateString()
	var order Order
	// Bounded retry on the unique orders.out_trade_no index: the whole
	// transaction rolls back, so re-running it with a fresh number is safe.
	var createErr error
	for attempt := 1; attempt <= orderNoAttempts; attempt++ {
		order, createErr = uc.repo.CreateOrder(ctx, CreateOrderArgs{
			UserID: req.UserID, AddressID: req.AddressID, OutTradeNo: orderNo,
			Currency: DefaultCurrency, Items: items, IdempotencyKey: req.IdempotencyKey,
			RequestHash: requestHash, PaymentTimeout: uc.policy.PaymentTimeout,
		})
		if createErr == nil || !errors.Is(createErr, ErrOrderNoCollision) {
			break
		}
		uc.log.WithContext(ctx).Warnw("msg", "order number collision, retrying", "attempt", attempt, "order_no", orderNo)
		orderNo = uc.idGen.GenerateString()
	}
	if createErr != nil {
		return nil, createErr
	}
	return uc.orderResponse(ctx, order)
}

func hashOrderRequest(userID, addressID int64, items []OrderItemInput) (string, error) {
	normalized := struct {
		UserID    int64            `json:"user_id"`
		AddressID int64            `json:"address_id"`
		Items     []OrderItemInput `json:"items"`
	}{UserID: userID, AddressID: addressID, Items: items}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func (uc *orderUsecase) GetOrder(ctx context.Context, id int64, actor Actor) (*Order, error) {
	if err := actor.Validate(); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, ErrOrderNotFound
	}
	var order Order
	var err error
	switch {
	case actor.IsAdmin():
		order, err = uc.repo.GetOrder(ctx, id)
	case actor.Allows(CapShipOrder):
		// Merchants retain buyer access as well as access to their own sales.
		order, err = uc.repo.GetOrder(ctx, id)
		if err == nil && order.UserID != actor.ID && !actor.CanManageMerchant(order.MerchantID) {
			return nil, ErrOrderNotFound
		}
	default:
		order, err = uc.repo.GetOrderByUser(ctx, id, actor.ID)
	}
	if err != nil {
		return nil, err
	}
	return uc.orderResponse(ctx, order)
}

func (uc *orderUsecase) ListOrders(ctx context.Context, actor Actor, req *ListOrdersReq) ([]Order, int64, error) {
	if err := actor.Validate(); err != nil {
		return nil, 0, err
	}
	if req == nil || (req.UserID <= 0 && req.MerchantID <= 0 && !actor.IsAdmin() && !actor.Allows(CapShipOrder)) {
		return nil, 0, ErrOrderInputInvalid
	}
	// Scoping must not mutate a caller-owned request.
	scoped := *req
	req = &scoped
	pagination, err := NewOffsetPage(req.Limit, req.Offset)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case actor.IsAdmin():
		// Administrators may filter by user, by merchant, or list everything.
	case actor.Allows(CapShipOrder):
		// Explicit user_id=self without a merchant filter selects purchases.
		// Otherwise retain the merchant's default, strictly scoped sales view.
		if req.UserID != actor.ID || req.MerchantID != 0 {
			req.UserID = 0
			req.MerchantID = actor.ID
		}
	default:
		if actor.ID != req.UserID {
			return nil, 0, errors.Forbidden("FORBIDDEN", "resource does not belong to the authenticated user")
		}
		// Buyer self-service never selects somebody's merchant sales page.
		req.MerchantID = 0
	}
	req.Limit, req.Offset = pagination.Limit, pagination.Offset
	orders, total, err := uc.repo.ListOrderPage(ctx, *req)
	if err != nil {
		return nil, 0, err
	}
	// Cache misses coalesced by singleflight may share the backing array.
	orders = slices.Clone(orders)
	for i := range orders {
		if err := uc.decryptShipping(&orders[i]); err != nil {
			return nil, 0, err
		}
	}
	uc.signCovers(ctx, orders)
	return orders, total, nil
}

func (uc *orderUsecase) CancelOrder(ctx context.Context, id, userID int64) error {
	if id <= 0 || userID <= 0 {
		return ErrOrderNotFound
	}
	return uc.repo.CancelOrderByUser(ctx, id, userID)
}

func (uc *orderUsecase) orderResponse(ctx context.Context, order Order) (*Order, error) {
	if err := uc.decryptShipping(&order); err != nil {
		return nil, err
	}
	rows := []Order{order}
	uc.signCovers(ctx, rows)
	return &rows[0], nil
}

// Sign only authorized orders, after checkout commits and outside shared cache
// loads. An unavailable image must not turn a committed purchase into an error.
func (uc *orderUsecase) signCovers(ctx context.Context, orders []Order) {
	if uc.storage == nil {
		return
	}
	var ids []int64
	for i := range orders {
		for _, item := range orders[i].Items {
			if item.CoverMediaID > 0 {
				ids = append(ids, orders[i].ID)
				orders[i].Items = slices.Clone(orders[i].Items)
				break
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	refs, err := uc.repo.OrderCoverObjects(ctx, ids)
	if err != nil {
		uc.log.WithContext(ctx).Warnw("msg", "load order covers failed", "error", err)
		return
	}
	urls := make(map[int64]string, len(refs))
	for id, ref := range refs {
		url, err := uc.storage.ReadURL(ctx, ref, uc.readTTL)
		if err != nil {
			uc.log.WithContext(ctx).Warnw("msg", "sign order cover failed", "media_id", id, "error", err)
			continue
		}
		urls[id] = url
	}
	for _, order := range orders {
		for i, item := range order.Items {
			if item.CoverMediaID > 0 {
				order.Items[i].CoverImage = urls[item.CoverMediaID]
			}
		}
	}
}
