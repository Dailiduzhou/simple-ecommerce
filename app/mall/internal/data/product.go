package data

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"
)

var _ biz.ProductRepo = (*ProductRepo)(nil)

type ProductRepo struct {
	data *Data
	tx   biz.TxManager
	log  *log.Helper
}

func NewProductRepo(data *Data, tx biz.TxManager, logger log.Logger) *ProductRepo {
	return &ProductRepo{data: data, tx: tx, log: log.NewHelper(logger)}
}

func optionalMerchantID(merchantID int64) pgtype.Int8 {
	if merchantID <= 0 {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: merchantID, Valid: true}
}

func (r *ProductRepo) CreateProduct(ctx context.Context, merchantID, categoryID int64, name string, price decimal.Decimal, discount decimal.Decimal, stock int32, status int16, coverImage []biz.MediaInfo, mediaAssets []biz.MediaInfo, descrption string) (*biz.Product, error) {
	if err := biz.ProductDiscount(discount); err != nil {
		return nil, err
	}
	if err := biz.ValidateProductStatus(int32(status)); err != nil {
		return nil, err
	}
	minor, err := biz.ProductPriceMinor(price)
	if err != nil {
		return nil, err
	}
	var p db.Product
	err = r.tx.InTx(ctx, func(ctx context.Context) error {
		q := r.data.DB(ctx)
		if err := lockCollectingMerchant(ctx, q, merchantID); err != nil {
			return err
		}
		images, err := prepareProductImages(ctx, q, merchantID, 0, coverImage, mediaAssets)
		if err != nil {
			return err
		}
		coverImageJSON, mediaAssetsJSON, err := images.marshal()
		if err != nil {
			return err
		}
		p, err = q.CreateProduct(ctx, db.CreateProductParams{
			MerchantID:  merchantID,
			CategoryID:  categoryID,
			Name:        name,
			PriceMinor:  minor,
			Discount:    discount,
			Stock:       stock,
			Status:      status,
			CoverImage:  coverImageJSON,
			MediaAssets: mediaAssetsJSON,
			Description: pgtype.Text{String: descrption, Valid: descrption != ""},
		})
		if err != nil {
			return err
		}
		return images.bind(ctx, q, p.ID)
	})
	if err != nil {
		return nil, productWriteError(err)
	}
	bizProduct := toBizProduct(p)
	invalidateProductLists(ctx, r.data, r.log, categoryID)
	return &bizProduct, nil
}

func (r *ProductRepo) DecrProductStock(ctx context.Context, ID int64, amount int32) (int32, error) {
	q := querierFromContext(ctx, r.data.q)
	product, err := q.GetProduct(ctx, ID)
	if err != nil {
		return 0, err
	}
	stock, err := q.DecrProductStock(ctx, db.DecrProductStockParams{
		ID:    ID,
		Stock: amount,
	})
	if err != nil {
		return 0, err
	}
	invalidateProductLists(ctx, r.data, r.log, product.CategoryID)
	return stock, nil
}

func (r *ProductRepo) ListProducts(ctx context.Context, merchantID int64, includeOffShelf bool, limit int32, offset int32) ([]biz.Product, error) {
	rows, err := r.data.DB(ctx).ListProducts(ctx, db.ListProductsParams{IncludeOffShelf: includeOffShelf, MerchantID: optionalMerchantID(merchantID), LimitRows: limit, OffsetRows: offset})
	if err != nil {
		return nil, err
	}
	return toBizProducts(rows), nil
}

func (r *ProductRepo) ListProductsByCategory(ctx context.Context, merchantID, categoryID int64, includeOffShelf bool, limit int32, offset int32) ([]biz.Product, error) {
	rows, err := r.data.DB(ctx).ListProductsByCategory(ctx, db.ListProductsByCategoryParams{CategoryID: categoryID, IncludeOffShelf: includeOffShelf, MerchantID: optionalMerchantID(merchantID), LimitRows: limit, OffsetRows: offset})
	if err != nil {
		return nil, err
	}
	return toBizProducts(rows), nil
}

func (r *ProductRepo) GetProduct(ctx context.Context, id int64) (*biz.Product, error) {
	q := querierFromContext(ctx, r.data.q)
	row, err := q.GetProduct(ctx, id)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, productWriteError(err)
	}
	value := toBizProduct(row)
	return &value, nil
}

func (r *ProductRepo) SoftDeleteProduct(ctx context.Context, id int64) error {
	var existing db.Product
	err := r.tx.InTx(ctx, func(ctx context.Context) error {
		q := r.data.DB(ctx)
		var err error
		existing, err = q.GetProductForOrder(ctx, id)
		if err != nil {
			return err
		}
		if err := q.SoftDeleteProduct(ctx, id); err != nil {
			return err
		}
		return q.UnbindProductImages(ctx, id)
	})
	if err != nil {
		return productWriteError(err)
	}
	invalidateProductLists(ctx, r.data, r.log, existing.CategoryID)
	return nil
}

func (r *ProductRepo) UpdateProduct(ctx context.Context, id int64, categoryID int64, name string, price decimal.Decimal, discount decimal.Decimal, coverImage []biz.MediaInfo, mediaAssets []biz.MediaInfo, descrption string) (*biz.Product, error) {
	if err := biz.ProductDiscount(discount); err != nil {
		return nil, err
	}
	minor, err := biz.ProductPriceMinor(price)
	if err != nil {
		return nil, err
	}
	var existing, p db.Product
	err = r.tx.InTx(ctx, func(ctx context.Context) error {
		q := r.data.DB(ctx)
		var err error
		existing, err = q.GetProductForOrder(ctx, id)
		if err != nil {
			return err
		}
		images, err := prepareProductImages(ctx, q, existing.MerchantID, id, coverImage, mediaAssets)
		if err != nil {
			return err
		}
		coverImageJSON, mediaAssetsJSON, err := images.marshal()
		if err != nil {
			return err
		}
		p, err = q.UpdateProduct(ctx, db.UpdateProductParams{
			ID:          id,
			CategoryID:  categoryID,
			Name:        name,
			PriceMinor:  minor,
			Discount:    discount,
			CoverImage:  coverImageJSON,
			MediaAssets: mediaAssetsJSON,
			Description: pgtype.Text{String: descrption, Valid: descrption != ""},
		})
		if err != nil {
			return err
		}
		if err := q.UnbindProductImages(ctx, id); err != nil {
			return err
		}
		return images.bind(ctx, q, id)
	})
	if err != nil {
		return nil, productWriteError(err)
	}
	bizProduct := toBizProduct(p)
	invalidateProductLists(ctx, r.data, r.log, existing.CategoryID, categoryID)
	return &bizProduct, nil
}

func (r *ProductRepo) UpdateProductStatus(ctx context.Context, ID int64, status int32) error {
	if err := biz.ValidateProductStatus(status); err != nil {
		return err
	}
	var updated db.Product
	mutate := func(ctx context.Context) error {
		q := r.data.DB(ctx)
		merchantID, err := q.GetProductMerchant(ctx, ID)
		if err != nil {
			return err
		}
		if biz.ProductStatus(status) == biz.ProductOnShelf {
			if err := lockCollectingMerchant(ctx, q, merchantID); err != nil {
				return err
			}
		}
		updated, err = q.UpdateProductStatus(ctx, db.UpdateProductStatusParams{
			ID: ID, Status: int16(status), MerchantID: merchantID,
		})
		return err
	}
	var err error
	if inTransaction(ctx) {
		err = mutate(ctx)
	} else {
		err = r.tx.InTx(ctx, mutate)
	}
	if stderrors.Is(err, pgx.ErrNoRows) {
		return biz.ErrProductNotFound
	}
	if err != nil {
		return err
	}
	invalidateProductLists(ctx, r.data, r.log, updated.CategoryID)
	return nil
}

func lockCollectingMerchant(ctx context.Context, q db.Querier, merchantID int64) error {
	role, err := q.LockUserRoleForShare(ctx, merchantID)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return errors.NotFound("PRODUCT_MERCHANT_NOT_FOUND", "collecting merchant account not found")
	}
	if err != nil {
		return err
	}
	if !biz.Role(role).IsMerchant() {
		return errors.BadRequest("PRODUCT_MERCHANT_ROLE_INVALID", "the collecting account must have the merchant role")
	}
	return nil
}

func toBizProduct(p db.Product) biz.Product {
	return biz.Product{
		ID:          p.ID,
		MerchantID:  p.MerchantID,
		CategoryID:  p.CategoryID,
		Name:        p.Name,
		Price:       decimal.NewFromInt(p.PriceMinor).Shift(-2),
		Discount:    p.Discount,
		Stock:       p.Stock,
		Status:      p.Status,
		CoverImage:  parseMediaInfoJSON(p.CoverImage),
		MediaAssets: parseMediaInfoJSON(p.MediaAssets),
		Description: p.Description.String,
		CreatedAt:   p.CreatedAt.Time,
		UpdatedAt:   p.UpdatedAt.Time,
		DeletedAt:   timePtr(p.DeletedAt),
	}
}

func toBizProducts(ps []db.Product) []biz.Product {
	result := make([]biz.Product, len(ps))
	for i, p := range ps {
		result[i] = toBizProduct(p)
	}
	return result
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	return &t.Time
}

func parseMediaInfoJSON(data []byte) []biz.MediaInfo {
	if len(data) == 0 {
		return nil
	}
	var result []biz.MediaInfo
	if err := json.Unmarshal(data, &result); err != nil {
		return nil
	}
	return result
}

func (r *ProductRepo) CountProducts(ctx context.Context, merchantID, categoryID int64, includeOffShelf bool) (int64, error) {
	if categoryID > 0 {
		return r.data.DB(ctx).CountProductsByCategory(ctx, db.CountProductsByCategoryParams{CategoryID: categoryID, IncludeOffShelf: includeOffShelf, MerchantID: optionalMerchantID(merchantID)})
	}
	return r.data.DB(ctx).CountProducts(ctx, db.CountProductsParams{IncludeOffShelf: includeOffShelf, MerchantID: optionalMerchantID(merchantID)})
}
