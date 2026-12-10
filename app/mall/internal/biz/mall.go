package biz

import (
	"context"
	"math"
	"time"

	mallv1 "github.com/Dailiduzhou/simple-ecommerce/api/mall/v1"
	"github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/shopspring/decimal"
)

// ProductPriceMinor validates before converting: decimal.IntPart truncates
// overflowing big integers instead of reporting an error.
func ProductPriceMinor(price decimal.Decimal) (int64, error) {
	if !productDecimalComplexityOK(price) {
		return 0, invalidProductPrice()
	}
	minor := price.Shift(2)
	if minor.IsNegative() || !minor.Equal(minor.Truncate(0)) || minor.GreaterThan(decimal.NewFromInt(math.MaxInt64)) {
		return 0, errors.BadRequest("PRODUCT_PRICE_INVALID", "price must be non-negative, use at most two decimal places and fit int64 minor units")
	}
	return minor.IntPart(), nil
}

// ProductDiscount validates the discount rate: a rate outside (0, 1] would
// either raise the charged price above the list price or zero it out, so
// both are rejected instead of silently mischarging.
func ProductDiscount(discount decimal.Decimal) error {
	if !productDecimalComplexityOK(discount) || !discount.IsPositive() || discount.GreaterThan(decimal.NewFromInt(1)) || !discount.Equal(discount.Round(2)) {
		return errors.BadRequest("PRODUCT_DISCOUNT_INVALID", "discount must be in (0,1] with at most two decimal places")
	}
	return nil
}

// EffectivePriceMinor applies the discount rate to a minor-unit price with
// half-up rounding. Order pricing and product responses must both go through
// this helper so the displayed price can never diverge from the charged one.
// A result of zero is legal here: order creation already rejects non-positive
// totals with a domain conflict, and a rendered price of 0 is truthful.
func EffectivePriceMinor(priceMinor int64, discount decimal.Decimal) (int64, error) {
	if priceMinor < 0 {
		return 0, errors.BadRequest("PRODUCT_PRICE_INVALID", "price must be non-negative")
	}
	if err := ProductDiscount(discount); err != nil {
		return 0, err
	}
	effective := decimal.NewFromInt(priceMinor).Mul(discount).Round(0)
	return effective.IntPart(), nil
}

type Product struct {
	ID int64
	// MerchantID is the account that owns and sells this product. Catalog
	// writes are scoped to it; order creation copies it onto the order.
	MerchantID  int64
	CategoryID  int64
	Name        string
	Price       decimal.Decimal
	Discount    decimal.Decimal
	Stock       int32
	Status      int16
	CoverImage  []MediaInfo
	MediaAssets []MediaInfo
	Description string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

type MediaInfo struct {
	MediaID     int64 `json:",omitempty"`
	OssURL      string
	BucketName  string
	ObjectKey   string
	ContentType string
	Size        int64
}

type ProductRepo interface {
	CreateProduct(ctx context.Context, merchantID, categoryID int64, name string, price decimal.Decimal, discount decimal.Decimal, stock int32, status int16, coverImage []MediaInfo, mediaAssets []MediaInfo, descrption string) (*Product, error)
	DecrProductStock(ctx context.Context, ID int64, amount int32) (int32, error)
	GetProduct(ctx context.Context, id int64) (*Product, error)
	// GetProductForManagement bypasses the read cache for authorization decisions.
	GetProductForManagement(ctx context.Context, id int64) (*Product, error)
	// ListProductPage: includeOffShelf is a merchant's management view.
	ListProductPage(ctx context.Context, merchantID, categoryID int64, includeOffShelf bool, limit, offset int32) ([]Product, int64, error)
	SoftDeleteProduct(ctx context.Context, id int64) error
	UpdateProduct(ctx context.Context, id int64, categoryID int64, name string, price decimal.Decimal, discount decimal.Decimal, coverImage []MediaInfo, mediaAssets []MediaInfo, descrption string) (*Product, error)
	AdjustStock(context.Context, StockAdjustmentInput) (*StockAdjustment, error)
	UpdateProductStatus(ctx context.Context, ID int64, status int32) error
}

type ProductUsecase interface {
	// CreateProduct: an administrator must name the owning merchant; a merchant
	// always creates for themselves.
	CreateProduct(ctx context.Context, actor Actor, merchantID, categoryID int64, name string, priceStr string, discountStr string, stock int32, status int16, coverImage MediaInfo, mediaAssets []MediaInfo, descrption string) (*Product, error)
	GetProduct(ctx context.Context, actor Actor, id int64) (*Product, error)
	// ListProducts: includeOffShelf is the merchant management view. The service
	// grants it only to callers who manage the listed merchant.
	ListProducts(ctx context.Context, merchantID, categoryID int64, includeOffShelf bool, pageSize int32, page int32) ([]Product, int32, error)
	UpdateProduct(ctx context.Context, actor Actor, id int64, categoryID int64, name string, priceStr string, discountStr string, coverImage MediaInfo, mediaAssets []MediaInfo, descrption string) (*Product, error)
	AdjustStock(context.Context, Actor, StockAdjustmentInput) (*StockAdjustment, error)
	UpdateProductStatus(ctx context.Context, actor Actor, id int64, status int32) error
	DeleteProduct(ctx context.Context, actor Actor, id int64) error
}

// requireProductManager loads the authoritative product row and enforces both
// the catalog capability and merchant ownership. Not-found is returned for a
// missing row; another merchant's row is forbidden.
func (uc *productUsecase) requireProductManager(ctx context.Context, actor Actor, id int64) (*Product, error) {
	if err := actor.Require(CapManageCatalog); err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, ErrProductNotFound
	}
	product, err := uc.repo.GetProductForManagement(ctx, id)
	if err != nil {
		return nil, err
	}
	if product == nil {
		return nil, ErrProductNotFound
	}
	if err := actor.RequireMerchant(product.MerchantID); err != nil {
		return nil, err
	}
	return product, nil
}

type productUsecase struct {
	repo ProductRepo
	log  *log.Helper
}

func NewProductUsecase(repo ProductRepo, logger log.Logger) ProductUsecase {
	return &productUsecase{repo: repo, log: log.NewHelper(logger)}
}

func (uc *productUsecase) CreateProduct(ctx context.Context, actor Actor, merchantID, categoryID int64, name string, priceStr string, discountStr string, stock int32, status int16, coverImage MediaInfo, mediaAssets []MediaInfo, descrption string) (*Product, error) {
	if err := actor.Require(CapManageCatalog); err != nil {
		return nil, err
	}
	if actor.IsAdmin() {
		if merchantID <= 0 {
			return nil, errors.BadRequest("MERCHANT_REQUIRED", "an administrator must specify the owning merchant")
		}
	} else {
		// Merchants cannot create inventory for another account, even by
		// guessing IDs in the body.
		if merchantID != 0 && merchantID != actor.ID {
			return nil, errors.Forbidden("FORBIDDEN", "merchants may only create their own products")
		}
		merchantID = actor.ID
	}
	if err := ValidateProductStatus(int32(status)); err != nil {
		return nil, err
	}
	if stock < 0 {
		return nil, errors.BadRequest("PRODUCT_STOCK_INVALID", "initial stock must be non-negative")
	}
	price, err := ParseProductPrice(priceStr)
	if err != nil {
		return nil, err
	}
	discount, err := ParseProductDiscount(discountStr)
	if err != nil {
		return nil, err
	}
	cover := productCover(coverImage)
	name, err = ValidateProductInput(categoryID, name, descrption, cover, mediaAssets)
	if err != nil {
		return nil, err
	}
	return uc.repo.CreateProduct(ctx, merchantID, categoryID, name, price, discount, stock, status, cover, mediaAssets, descrption)
}

func (uc *productUsecase) GetProduct(ctx context.Context, actor Actor, id int64) (*Product, error) {
	// Cache invalidation is eventually consistent on failure. Decide visibility
	// using the authoritative row, not a potentially stale on-shelf snapshot.
	product, err := uc.repo.GetProductForManagement(ctx, id)
	if err != nil {
		return nil, err
	}
	if product == nil || (ProductStatus(product.Status) != ProductOnShelf && !actor.CanManageMerchant(product.MerchantID)) {
		return nil, ErrProductNotFound
	}
	return product, nil
}

func (uc *productUsecase) ListProducts(ctx context.Context, merchantID, categoryID int64, includeOffShelf bool, pageSize int32, page int32) ([]Product, int32, error) {
	pagination, err := NewPage(page, pageSize)
	if err != nil {
		return nil, 0, err
	}
	ps, total, err := uc.repo.ListProductPage(ctx, merchantID, categoryID, includeOffShelf, pagination.Limit, pagination.Offset)
	return ps, int32(total), err
}

func (uc *productUsecase) UpdateProduct(ctx context.Context, actor Actor, id int64, categoryID int64, name string, priceStr string, discountStr string, coverImage MediaInfo, mediaAssets []MediaInfo, descrption string) (*Product, error) {
	// Reject malformed client input before loading the row: a 400 about the
	// caller's own payload cannot leak another merchant's product existence.
	price, err := ParseProductPrice(priceStr)
	if err != nil {
		return nil, err
	}
	discount, err := ParseProductDiscount(discountStr)
	if err != nil {
		return nil, err
	}
	cover := productCover(coverImage)
	name, err = ValidateProductInput(categoryID, name, descrption, cover, mediaAssets)
	if err != nil {
		return nil, err
	}
	if _, err := uc.requireProductManager(ctx, actor, id); err != nil {
		return nil, err
	}
	return uc.repo.UpdateProduct(ctx, id, categoryID, name, price, discount, cover, mediaAssets, descrption)
}

func (uc *productUsecase) UpdateProductStatus(ctx context.Context, actor Actor, id int64, status int32) error {
	if _, err := uc.requireProductManager(ctx, actor, id); err != nil {
		return err
	}
	if err := ValidateProductStatus(status); err != nil {
		return err
	}
	return uc.repo.UpdateProductStatus(ctx, id, status)
}

func (uc *productUsecase) DeleteProduct(ctx context.Context, actor Actor, id int64) error {
	if _, err := uc.requireProductManager(ctx, actor, id); err != nil {
		return err
	}
	return uc.repo.SoftDeleteProduct(ctx, id)
}

func productCover(cover MediaInfo) []MediaInfo {
	if cover == (MediaInfo{}) {
		return nil
	}
	return []MediaInfo{cover}
}

func mediaFromCoverURL(coverURL string) []MediaInfo {
	if coverURL == "" {
		return nil
	}
	return []MediaInfo{{OssURL: coverURL}}
}

type Category struct {
	ID        int64
	ParentID  int64
	Name      string
	SortOrder int32
	CreatedAt time.Time
	UpdatedAt time.Time
}

type CategoryRepo interface {
	CreateCategory(ctx context.Context, parentID int64, name string, sortOrder int32) (*Category, error)
	DeleteCategory(ctx context.Context, id int64) error
	GetCategory(ctx context.Context, id int64) (*Category, error)
	ListSubCategories(ctx context.Context, parentID int64, limit, offset int32) ([]Category, error)
	ListTopCategories(ctx context.Context, limit, offset int32) ([]Category, error)
	UpdateCategory(ctx context.Context, id int64, name string, sortOrder int32) (*Category, error)
}

type CategoryUsecase interface {
	CreateCategory(ctx context.Context, parentID int64, name string, sortOrder int32) (*Category, error)
	GetCategory(ctx context.Context, id int64) (*Category, error)
	ListCategories(ctx context.Context, parentID int64, page, pageSize int32) ([]Category, error)
	UpdateCategory(ctx context.Context, id int64, name string, sortOrder int32) (*Category, error)
	DeleteCategory(ctx context.Context, id int64) error
}

// Category deletion is refused while anything still references the row: the
// category tree and product FKs must be reparented first (closed loop instead
// of a silent FK failure or an accidental ON DELETE SET NULL reparent).
var (
	ErrCategoryNotFound    = mallv1.ErrorCategoryNotFound("category not found")
	ErrCategoryHasProducts = mallv1.ErrorCategoryHasProducts("category still has products")
	ErrCategoryHasChildren = mallv1.ErrorCategoryHasChildren("category still has subcategories")
)

type categoryUsecase struct {
	repo CategoryRepo
	log  *log.Helper
}

func NewCategoryUsecase(repo CategoryRepo, logger log.Logger) CategoryUsecase {
	return &categoryUsecase{repo: repo, log: log.NewHelper(logger)}
}

func (uc *categoryUsecase) CreateCategory(ctx context.Context, parentID int64, rawName string, sortOrder int32) (*Category, error) {
	if parentID < 0 {
		return nil, errors.BadRequest("CATEGORY_PARENT_INVALID", "parent_id must be a positive category id or 0 for a top-level category")
	}
	name, err := validateCategoryName(rawName)
	if err != nil {
		return nil, err
	}
	if parentID > 0 {
		parent, err := uc.repo.GetCategory(ctx, parentID)
		if err != nil {
			return nil, err
		}
		if parent == nil {
			return nil, mallv1.ErrorCategoryNotFound("parent category %d not found", parentID)
		}
	}
	return uc.repo.CreateCategory(ctx, parentID, name, sortOrder)
}

func (uc *categoryUsecase) GetCategory(ctx context.Context, id int64) (*Category, error) {
	return uc.repo.GetCategory(ctx, id)
}

func (uc *categoryUsecase) ListCategories(ctx context.Context, parentID int64, page, pageSize int32) ([]Category, error) {
	p, err := NewPage(page, pageSize)
	if err != nil {
		return nil, err
	}
	if parentID > 0 {
		return uc.repo.ListSubCategories(ctx, parentID, p.Limit, p.Offset)
	}
	return uc.repo.ListTopCategories(ctx, p.Limit, p.Offset)
}

func (uc *categoryUsecase) UpdateCategory(ctx context.Context, id int64, rawName string, sortOrder int32) (*Category, error) {
	name, err := validateCategoryName(rawName)
	if err != nil {
		return nil, err
	}
	return uc.repo.UpdateCategory(ctx, id, name, sortOrder)
}

func (uc *categoryUsecase) DeleteCategory(ctx context.Context, id int64) error {
	return uc.repo.DeleteCategory(ctx, id)
}

type Event struct {
	ID          int64
	Name        string
	Status      int16
	CoverImage  []MediaInfo
	MediaAssets []MediaInfo
	Description string
	StartAt     time.Time
	EndAt       time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

type EventRepo interface {
	CreateEvent(ctx context.Context, name string, status int16, coverImage []MediaInfo, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error)
	DeleteEvent(ctx context.Context, id int64) error
	GetEvent(ctx context.Context, id int64) (*Event, error)
	ListEvents(ctx context.Context, status *int32, limit int32, offset int32) ([]Event, error)
	UpdateEvent(ctx context.Context, id int64, name string, coverImage []MediaInfo, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error)
	UpdateEventStatus(ctx context.Context, id int64, status int32) error
}

type EventUsecase interface {
	CreateEvent(ctx context.Context, name string, status int16, coverImage string, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error)
	GetEvent(ctx context.Context, id int64) (*Event, error)
	ListEvents(ctx context.Context, status *int32, pageSize int32, page int32) ([]Event, error)
	UpdateEvent(ctx context.Context, id int64, name string, coverImage string, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error)
	UpdateEventStatus(ctx context.Context, id int64, status int32) error
	DeleteEvent(ctx context.Context, id int64) error
}

type eventUsecase struct {
	repo EventRepo
	log  *log.Helper
}

func NewEventUsecase(repo EventRepo, logger log.Logger) EventUsecase {
	return &eventUsecase{repo: repo, log: log.NewHelper(logger)}
}

func (uc *eventUsecase) CreateEvent(ctx context.Context, rawName string, status int16, coverImage string, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error) {
	if err := ValidateEventStatus(int32(status)); err != nil {
		return nil, err
	}
	if err := validateEventWindow(startAt, endAt); err != nil {
		return nil, err
	}
	name, err := validateEventName(rawName)
	if err != nil {
		return nil, err
	}
	cover := mediaFromCoverURL(coverImage)
	return uc.repo.CreateEvent(ctx, name, status, cover, mediaAssets, description, startAt, endAt)
}

// validateEventWindow mirrors the events_window_check constraint so an invalid
// window is a 400 instead of a 500 from the check violation.
func validateEventWindow(startAt, endAt time.Time) error {
	if startAt.IsZero() || endAt.IsZero() || !endAt.After(startAt) {
		return mallv1.ErrorEventInvalidWindow("event end must be after its start")
	}
	return nil
}

func (uc *eventUsecase) GetEvent(ctx context.Context, id int64) (*Event, error) {
	return uc.repo.GetEvent(ctx, id)
}

func (uc *eventUsecase) ListEvents(ctx context.Context, status *int32, pageSize int32, page int32) ([]Event, error) {
	if status != nil {
		if err := ValidateEventStatus(*status); err != nil {
			return nil, err
		}
	}
	pagination, err := NewPage(page, pageSize)
	if err != nil {
		return nil, err
	}
	return uc.repo.ListEvents(ctx, status, pagination.Limit, pagination.Offset)
}

func (uc *eventUsecase) UpdateEvent(ctx context.Context, id int64, rawName string, coverImage string, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error) {
	if err := validateEventWindow(startAt, endAt); err != nil {
		return nil, err
	}
	name, err := validateEventName(rawName)
	if err != nil {
		return nil, err
	}
	cover := mediaFromCoverURL(coverImage)
	return uc.repo.UpdateEvent(ctx, id, name, cover, mediaAssets, description, startAt, endAt)
}

func (uc *eventUsecase) UpdateEventStatus(ctx context.Context, id int64, status int32) error {
	if err := ValidateEventStatus(status); err != nil {
		return err
	}
	return uc.repo.UpdateEventStatus(ctx, id, status)
}

func (uc *eventUsecase) DeleteEvent(ctx context.Context, id int64) error {
	return uc.repo.DeleteEvent(ctx, id)
}
