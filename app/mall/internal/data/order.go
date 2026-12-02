package data

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/conf"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/Dailiduzhou/simple-ecommerce/pkg/phonecrypto"
	"github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var _ biz.OrderRepo = (*OrderRepo)(nil)

type OrderRepo struct {
	data        *Data
	tx          biz.TxManager
	jobs        biz.OrderMQRepo
	phoneSecret string
	log         *log.Helper
}

func NewOrderRepo(data *Data, tx biz.TxManager, logger log.Logger) *OrderRepo {
	return NewOrderRepoWithJobs(data, tx, nil, nil, logger)
}

func NewOrderRepoWithJobs(data *Data, tx biz.TxManager, jobs biz.OrderMQRepo, auth *conf.Auth, logger log.Logger) *OrderRepo {
	return &OrderRepo{data: data, tx: tx, jobs: jobs, phoneSecret: auth.GetPhoneSecret(), log: log.NewHelper(logger)}
}

func (r *OrderRepo) CreateOrder(ctx context.Context, args biz.CreateOrderArgs) (biz.Order, error) {
	if args.PaymentTimeout <= 0 {
		args.PaymentTimeout = 30 * time.Minute
	}
	var result biz.Order
	created := false
	err := r.tx.InTx(ctx, func(ctx context.Context) error {
		q := querierFromContext(ctx, nil)
		if q == nil {
			return fmt.Errorf("missing transaction querier")
		}
		// Stock decrements lock product rows, so the whole transaction must
		// always lock them in one order. The usecase sorts too, but the
		// repository cannot rely on its caller: sort a private copy here.
		itemInputs := append([]biz.OrderItemInput(nil), args.Items...)
		sort.SliceStable(itemInputs, func(i, j int) bool { return itemInputs[i].ProductID < itemInputs[j].ProductID })
		if err := q.LockOrderIdempotency(ctx, db.LockOrderIdempotencyParams{UserID: args.UserID, IdempotencyKey: args.IdempotencyKey}); err != nil {
			return err
		}
		existing, err := q.GetOrderByUserIdempotency(ctx, db.GetOrderByUserIdempotencyParams{
			UserID: args.UserID, IdempotencyKey: args.IdempotencyKey,
		})
		if err == nil {
			if existing.RequestHash != args.RequestHash {
				return biz.ErrIdempotencyKeyConflict
			}
			if existing.Status == biz.OrderStatusCancelled {
				// Returning a cancelled order would silently swallow the new
				// intent behind a "successful" response; force a fresh key.
				return biz.ErrIdempotencyKeyReused
			}
			result = toBizOrder(existing)
			result.Items, err = r.loadItemsWithQuerier(ctx, q, existing.ID)
			return err
		}
		if !stderrors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if len(itemInputs) == 0 {
			return biz.ErrOrderInputInvalid
		}
		merchantID, err := q.GetProductMerchant(ctx, itemInputs[0].ProductID)
		if stderrors.Is(err, pgx.ErrNoRows) {
			return biz.ErrProductNotFound
		}
		if err != nil {
			return err
		}
		if err := lockCheckoutAccounts(ctx, q, args.UserID, merchantID); err != nil {
			return err
		}
		address, err := q.GetShippingAddressForSnapshot(ctx, db.GetShippingAddressForSnapshotParams{ID: args.AddressID, UserID: args.UserID})
		if err != nil {
			if stderrors.Is(err, pgx.ErrNoRows) {
				return biz.ErrAddressNotFound
			}
			return err
		}

		// Validate the exact row protected by FOR SHARE, before reserving stock or
		// creating an order. Validating a prior address read leaves an update race.
		phone, err := phonecrypto.DecryptPhone(address.ReceiverPhoneEncrypt, []byte(r.phoneSecret))
		if err != nil {
			return errors.InternalServer("ORDER_SHIPPING_DECRYPT_FAILED", "cannot read order shipping information")
		}
		if err := biz.ValidateShippingAddress(address.ReceiverName, phone, address.Province, address.City, address.District, address.DetailAddress, address.AddressTag.String); err != nil {
			return err
		}

		type itemSnapshot struct {
			input     biz.OrderItemInput
			product   db.Product
			unitPrice int64
		}
		snapshots := make([]itemSnapshot, 0, len(itemInputs))
		var total int64
		for _, item := range itemInputs {
			product, err := q.GetProductForOrder(ctx, item.ProductID)
			if err != nil {
				if stderrors.Is(err, pgx.ErrNoRows) {
					return biz.ErrProductNotFound
				}
				return err
			}
			if product.Status != int16(biz.ProductOnShelf) || product.Stock < item.Quantity {
				return biz.ErrInsufficientStock
			}
			// Recheck against the locked rows; every item must belong to the
			// single merchant whose role is locked for this checkout.
			if product.MerchantID != merchantID {
				return biz.ErrOrderMultiMerchant
			}
			// Charge the discounted price and snapshot it on the item, so the
			// list price can never diverge from what the order actually costs.
			unitPrice, err := biz.EffectivePriceMinor(product.PriceMinor, product.Discount)
			if err != nil {
				return err
			}
			lineTotal, overflow := multiplyMoney(unitPrice, int64(item.Quantity))
			if overflow || total > math.MaxInt64-lineTotal {
				return fmt.Errorf("order total overflow")
			}
			total += lineTotal
			snapshots = append(snapshots, itemSnapshot{input: item, product: product, unitPrice: unitPrice})
		}
		if total <= 0 {
			return biz.ErrOrderAmountInvalid
		}

		order, err := q.CreateOrder(ctx, db.CreateOrderParams{
			UserID: args.UserID, MerchantID: merchantID, AddressID: args.AddressID, TotalAmountMinor: total,
			Currency: args.Currency, OutTradeNo: args.OutTradeNo, IdempotencyKey: args.IdempotencyKey,
			RequestHash: args.RequestHash, PaymentTimeoutSeconds: args.PaymentTimeout.Seconds(),
			ReceiverName: address.ReceiverName, ReceiverPhoneEncrypt: address.ReceiverPhoneEncrypt,
			ShippingProvince: address.Province, ShippingCity: address.City, ShippingDistrict: address.District,
			ShippingDetailAddress: address.DetailAddress,
		})
		if err != nil {
			return err
		}
		items := make([]biz.OrderItem, 0, len(snapshots))
		for _, snapshot := range snapshots {
			if _, err := q.DecrProductStock(ctx, db.DecrProductStockParams{ID: snapshot.input.ProductID, Stock: snapshot.input.Quantity}); err != nil {
				if stderrors.Is(err, pgx.ErrNoRows) {
					return biz.ErrInsufficientStock
				}
				return err
			}
			if _, err := q.CreateOrderItem(ctx, db.CreateOrderItemParams{
				OrderID: order.ID, ProductID: snapshot.input.ProductID, Quantity: snapshot.input.Quantity,
				UnitPriceMinor: snapshot.unitPrice, ProductNameSnapshot: snapshot.product.Name,
				CoverImageSnapshot: snapshot.product.CoverImage,
			}); err != nil {
				return err
			}
			items = append(items, toBizOrderItem(snapshot.input.ProductID, snapshot.product.CategoryID, snapshot.input.Quantity, snapshot.unitPrice, snapshot.product.Name, snapshot.product.CoverImage))
		}
		result = toBizOrder(order)
		result.Items = items
		if r.jobs == nil {
			return fmt.Errorf("order mq is not configured")
		}
		if _, err := r.jobs.EnqueueExpireOrderTx(ctx, biz.ExpireOrderArgs{OrderID: order.ID}, order.ExpiresAt.Time); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if stderrors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_orders_out_trade_no" {
			// The caller mints a fresh out_trade_no and retries; the transaction
			// above has already rolled back, so nothing was persisted.
			return biz.Order{}, biz.ErrOrderNoCollision
		}
		if stderrors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "idx_orders_user_idempotency" {
			existing, loadErr := r.data.q.GetOrderByUserIdempotency(ctx, db.GetOrderByUserIdempotencyParams{
				UserID: args.UserID, IdempotencyKey: args.IdempotencyKey,
			})
			if loadErr != nil {
				// Under read committed the winning transaction has committed
				// before the unique violation surfaces, so the row must exist;
				// a miss would mean the key was concurrently freed.
				if stderrors.Is(loadErr, pgx.ErrNoRows) {
					return biz.Order{}, biz.ErrIdempotencyKeyConflict
				}
				return biz.Order{}, loadErr
			}
			if existing.RequestHash != args.RequestHash {
				return biz.Order{}, biz.ErrIdempotencyKeyConflict
			}
			if existing.Status == biz.OrderStatusCancelled {
				return biz.Order{}, biz.ErrIdempotencyKeyReused
			}
			result = toBizOrder(existing)
			result.Items, loadErr = r.loadItems(ctx, existing.ID)
			if loadErr != nil {
				return biz.Order{}, loadErr
			}
		} else {
			return biz.Order{}, err
		}
	}
	batchCacheInvalidations(ctx, func(ctx context.Context) {
		if created {
			r.invalidateUserLists(ctx, result.UserID, result.MerchantID)
			for _, item := range result.Items {
				bumpCacheGeneration(ctx, r.data.rdb, r.log, redisKey("product", item.ProductID, "gen"))
				r.deleteKey(ctx, redisKey("product", item.ProductID))
				bumpCacheGeneration(ctx, r.data.rdb, r.log, "product:list:gen")
				bumpCacheGeneration(ctx, r.data.rdb, r.log, redisKey("product", "category", item.CategoryID, "gen"))
			}
		}
	})
	return result, nil
}

// Lock both accounts before any addresses or products, as deletion and role
// changes take user locks first. Lock by ID, and take only the stronger role
// lock for self-checkout rather than upgrading the buyer lock later.
func lockCheckoutAccounts(ctx context.Context, q db.Querier, buyerID, merchantID int64) error {
	lockBuyer := func() error {
		_, err := q.LockUserForReference(ctx, buyerID)
		if stderrors.Is(err, pgx.ErrNoRows) {
			return biz.ErrAddressNotFound
		}
		return err
	}
	if buyerID < merchantID {
		if err := lockBuyer(); err != nil {
			return err
		}
	}
	if err := lockCollectingMerchant(ctx, q, merchantID); err != nil {
		return err
	}
	if buyerID > merchantID {
		return lockBuyer()
	}
	return nil
}

func multiplyMoney(amount, quantity int64) (int64, bool) {
	if amount < 0 || quantity < 0 || (quantity != 0 && amount > math.MaxInt64/quantity) {
		return 0, true
	}
	return amount * quantity, false
}

func (r *OrderRepo) GetOrder(ctx context.Context, id int64) (biz.Order, error) {
	return r.getOrder(ctx, func() (db.Order, error) {
		return querierFromContext(ctx, r.data.q).GetOrder(ctx, id)
	})
}

func (r *OrderRepo) GetOrderByOrderNo(ctx context.Context, orderNo string) (biz.Order, error) {
	return r.getOrder(ctx, func() (db.Order, error) {
		return querierFromContext(ctx, r.data.q).GetOrderByOrderNo(ctx, orderNo)
	})
}

func (r *OrderRepo) GetOrderByUser(ctx context.Context, id, userID int64) (biz.Order, error) {
	return r.getOrder(ctx, func() (db.Order, error) {
		return querierFromContext(ctx, r.data.q).GetOrderByUser(ctx, db.GetOrderByUserParams{ID: id, UserID: userID})
	})
}

// Order details contain mutable money/fulfilment state. Read through to PostgreSQL:
// invalidation alone cannot prevent an older reader refilling stale state, and
// singleflight would also share a pre-transition snapshot with a later reader.
func (r *OrderRepo) getOrder(ctx context.Context, load func() (db.Order, error)) (biz.Order, error) {
	row, err := load()
	if stderrors.Is(err, pgx.ErrNoRows) {
		return biz.Order{}, biz.ErrOrderNotFound
	}
	if err != nil {
		return biz.Order{}, err
	}
	order := toBizOrder(row)
	order.Items, err = r.loadItems(ctx, row.ID)
	return order, err
}

func (r *OrderRepo) HasOngoingOrders(ctx context.Context, userID int64) (bool, error) {
	return querierFromContext(ctx, r.data.q).HasOngoingOrders(ctx, userID)
}

func (r *OrderRepo) ListOngoingOrdersByUser(ctx context.Context, userID int64, limit, offset int32) ([]biz.Order, error) {
	pagination, err := biz.NewOffsetPage(limit, offset)
	if err != nil {
		return nil, err
	}
	limit, offset = pagination.Limit, pagination.Offset
	genKey := redisKey("order", "user", "ongoing", userID, "gen")
	version := readCacheGeneration(ctx, r.data.rdb, r.log, genKey)
	cacheKey := generationCacheKey(version, redisKey("order", "user", "ongoing", userID, version.generation, limit, offset))
	return r.listOrders(ctx, cacheKey, func() ([]db.Order, error) {
		return querierFromContext(ctx, r.data.q).ListOngoingOrdersByUser(ctx, db.ListOngoingOrdersByUserParams{UserID: userID, Limit: limit, Offset: offset})
	})
}

func (r *OrderRepo) ListOrdersByMerchant(ctx context.Context, merchantID int64, ongoing bool, limit, offset int32) ([]biz.Order, error) {
	pagination, err := biz.NewOffsetPage(limit, offset)
	if err != nil {
		return nil, err
	}
	limit, offset = pagination.Limit, pagination.Offset
	genKey := redisKey("order", "merchant", merchantID, "gen")
	version := readCacheGeneration(ctx, r.data.rdb, r.log, genKey)
	cacheKey := generationCacheKey(version, redisKey("order", "merchant", merchantID, version.generation, ongoing, limit, offset))
	return r.listOrders(ctx, cacheKey, func() ([]db.Order, error) {
		return querierFromContext(ctx, r.data.q).ListOrdersByMerchant(ctx, db.ListOrdersByMerchantParams{MerchantID: merchantID, Ongoing: ongoing, LimitRows: limit, OffsetRows: offset})
	})
}

func (r *OrderRepo) CountOrdersByMerchant(ctx context.Context, merchantID int64, ongoing bool) (int64, error) {
	return querierFromContext(ctx, r.data.q).CountOrdersByMerchant(ctx, db.CountOrdersByMerchantParams{MerchantID: merchantID, Ongoing: ongoing})
}

func (r *OrderRepo) ListAllOrders(ctx context.Context, ongoing bool, limit, offset int32) ([]biz.Order, error) {
	pagination, err := biz.NewOffsetPage(limit, offset)
	if err != nil {
		return nil, err
	}
	limit, offset = pagination.Limit, pagination.Offset
	genKey := redisKey("order", "all", "gen")
	version := readCacheGeneration(ctx, r.data.rdb, r.log, genKey)
	cacheKey := generationCacheKey(version, redisKey("order", "all", version.generation, ongoing, limit, offset))
	return r.listOrders(ctx, cacheKey, func() ([]db.Order, error) {
		return querierFromContext(ctx, r.data.q).ListAllOrders(ctx, db.ListAllOrdersParams{Ongoing: ongoing, LimitRows: limit, OffsetRows: offset})
	})
}

func (r *OrderRepo) CountAllOrders(ctx context.Context, ongoing bool) (int64, error) {
	return querierFromContext(ctx, r.data.q).CountAllOrders(ctx, ongoing)
}

func (r *OrderRepo) ListOrdersByUser(ctx context.Context, userID int64, limit, offset int32) ([]biz.Order, error) {
	pagination, err := biz.NewOffsetPage(limit, offset)
	if err != nil {
		return nil, err
	}
	limit, offset = pagination.Limit, pagination.Offset
	genKey := redisKey("order", "user", userID, "gen")
	version := readCacheGeneration(ctx, r.data.rdb, r.log, genKey)
	cacheKey := generationCacheKey(version, redisKey("order", "user", userID, version.generation, limit, offset))
	return r.listOrders(ctx, cacheKey, func() ([]db.Order, error) {
		return querierFromContext(ctx, r.data.q).ListOrdersByUser(ctx, db.ListOrdersByUserParams{UserID: userID, Limit: limit, Offset: offset})
	})
}

func (r *OrderRepo) listOrders(ctx context.Context, cacheKey string, load func() ([]db.Order, error)) ([]biz.Order, error) {
	return cacheAside(ctx, r.data, r.log, cacheKey, r.getListCache, r.setListCache, func() ([]biz.Order, error) {
		rows, err := load()
		if err != nil {
			return nil, err
		}
		orders := make([]biz.Order, len(rows))
		ids := make([]int64, len(rows))
		for i, row := range rows {
			orders[i] = toBizOrder(row)
			orders[i].Items = []biz.OrderItem{}
			ids[i] = row.ID
		}
		if len(ids) == 0 {
			return orders, nil
		}
		items, err := querierFromContext(ctx, r.data.q).ListOrderItemsByOrderIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		byOrder := make(map[int64][]biz.OrderItem, len(ids))
		for _, item := range items {
			byOrder[item.OrderID] = append(byOrder[item.OrderID], toBizOrderItem(item.ProductID, 0, item.Quantity, item.UnitPriceMinor, item.ProductNameSnapshot, item.CoverImageSnapshot))
		}
		for i := range orders {
			if list := byOrder[orders[i].ID]; len(list) > 0 {
				orders[i].Items = list
			}
		}
		return orders, nil
	})
}

func (r *OrderRepo) CountOrdersByUser(ctx context.Context, userID int64) (int64, error) {
	return querierFromContext(ctx, r.data.q).CountOrdersByUser(ctx, userID)
}

func (r *OrderRepo) CountOngoingOrdersByUser(ctx context.Context, userID int64) (int64, error) {
	return querierFromContext(ctx, r.data.q).CountOngoingOrdersByUser(ctx, userID)
}

func (r *OrderRepo) CancelOrderByUser(ctx context.Context, id, userID int64) error {
	var order db.Order
	err := r.tx.InTx(ctx, func(ctx context.Context) error {
		q := querierFromContext(ctx, nil)
		var err error
		order, err = q.GetOrderByUserForUpdate(ctx, db.GetOrderByUserForUpdateParams{ID: id, UserID: userID})
		if err != nil {
			if stderrors.Is(err, pgx.ErrNoRows) {
				return biz.ErrOrderNotFound
			}
			return err
		}
		if order.Status == biz.OrderStatusCancelled {
			return nil
		}
		if order.Status != biz.OrderStatusPendingPayment {
			return biz.ErrOrderCannotCancel
		}
		payments, err := q.ListPaymentsByOrderForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if err := recoverUnsupportedPayments(ctx, q, r.data, r.log, payments); err != nil {
			return err
		}
		hasActive := false
		for _, payment := range payments {
			if biz.ReconciliationNeedsReview(payment.ReconciliationStatus) {
				return biz.ErrPaymentReconciliationRequired
			}
			switch payment.Status {
			case biz.PaymentStatusSuccess, biz.PaymentStatusRefunded:
				return biz.ErrOrderAlreadyPaid
			case biz.PaymentStatusCreating, biz.PaymentStatusPending, biz.PaymentStatusClosePending:
				hasActive = true
			}
		}
		if hasActive {
			return biz.ErrOrderHasActivePayment
		}
		if _, err := q.MarkOrderCancelling(ctx, id); err != nil {
			return err
		}
		if err := q.RestoreOrderItemStock(ctx, id); err != nil {
			return err
		}
		_, err = q.MarkOrderCancelled(ctx, id)
		return err
	})
	if err != nil {
		return err
	}
	batchCacheInvalidations(ctx, func(ctx context.Context) {
		r.invalidateOrder(ctx, toBizOrder(order))
		invalidateProductCachesForOrder(ctx, r.data, r.log, id)
	})
	return nil
}

func (r *OrderRepo) loadItems(ctx context.Context, orderID int64) ([]biz.OrderItem, error) {
	return r.loadItemsWithQuerier(ctx, querierFromContext(ctx, r.data.q), orderID)
}

func (r *OrderRepo) loadItemsWithQuerier(ctx context.Context, q db.Querier, orderID int64) ([]biz.OrderItem, error) {
	rows, err := q.ListOrderItems(ctx, orderID)
	if err != nil {
		return nil, err
	}
	items := make([]biz.OrderItem, len(rows))
	for i, row := range rows {
		items[i] = toBizOrderItem(row.ProductID, 0, row.Quantity, row.UnitPriceMinor, row.ProductNameSnapshot, row.CoverImageSnapshot)
	}
	return items, nil
}

func toBizOrderItem(productID, categoryID int64, quantity int32, price int64, name string, cover []byte) biz.OrderItem {
	var media []biz.MediaInfo
	_ = json.Unmarshal(cover, &media)
	coverURL := ""
	if len(media) > 0 {
		coverURL = media[0].OssURL
	}
	return biz.OrderItem{ProductID: productID, CategoryID: categoryID, ProductName: name, CoverImage: coverURL, Quantity: quantity, UnitPrice: price}
}

func (r *OrderRepo) invalidateOrder(ctx context.Context, order biz.Order) {
	deletes := []string{redisKey("order", order.ID), redisKey("order", "user", order.ID, order.UserID)}
	if order.OutTradeNo != "" {
		deletes = append(deletes, redisKey("order", "no", order.OutTradeNo))
	}
	r.invalidateUserLists(ctx, order.UserID, order.MerchantID, deletes...)
}

func (r *OrderRepo) invalidateUserLists(ctx context.Context, userID, merchantID int64, deletes ...string) {
	generations := []string{
		redisKey("order", "user", userID, "gen"),
		redisKey("order", "user", "ongoing", userID, "gen"),
		redisKey("order", "all", "gen"),
	}
	if merchantID > 0 {
		generations = append(generations, redisKey("order", "merchant", merchantID, "gen"))
	}
	scheduleCacheInvalidation(ctx, r.data.rdb, r.log, generations, deletes)
}

func (r *OrderRepo) getListCache(ctx context.Context, key string) ([]biz.Order, error) {
	return readJSONCache[[]biz.Order](ctx, r.data, key)
}

func (r *OrderRepo) setListCache(ctx context.Context, key string, orders []biz.Order) {
	writeJSONCache(ctx, r.data, r.log, key, orders, cacheTTL())
}

func (r *OrderRepo) deleteKey(ctx context.Context, key string) {
	deleteJSONCache(ctx, r.data, r.log, key)
}

func toBizOrder(row db.Order) biz.Order {
	return biz.Order{
		ID: row.ID, UserID: row.UserID, MerchantID: row.MerchantID, AddressID: row.AddressID, PaidPaymentID: row.PaidPaymentID.Int64,
		TotalAmount: row.TotalAmountMinor, Currency: row.Currency, Status: row.Status,
		IsCompleted: row.IsCompleted, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time,
		OutTradeNo: row.OutTradeNo, IdempotencyKey: row.IdempotencyKey, RequestHash: row.RequestHash,
		ExpiresAt: row.ExpiresAt.Time,
		Shipping: &biz.OrderShippingSnapshot{ReceiverName: row.ReceiverName, ReceiverPhoneEncrypt: row.ReceiverPhoneEncrypt,
			Province: row.ShippingProvince, City: row.ShippingCity, District: row.ShippingDistrict, DetailAddress: row.ShippingDetailAddress},
	}
}
