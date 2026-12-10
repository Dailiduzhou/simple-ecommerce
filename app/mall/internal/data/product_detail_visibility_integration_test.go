//go:build integration

package data

import (
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

func TestProductDetailVisibilityIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	repo := NewProductRepo(f.data, f.tx, log.DefaultLogger)
	products := biz.NewProductUsecase(repo, log.DefaultLogger)
	user := biz.Actor{ID: f.userID, Role: biz.RoleUser}
	merchant := biz.Actor{ID: f.merchantID, Role: biz.RoleMerchant}
	admin := biz.Actor{ID: f.userID, Role: biz.RoleAdmin}

	// Seed the old cached representation, then simulate a status change whose
	// invalidation has not reached Redis. The detail must not leak it.
	cached, err := repo.GetProduct(f.ctx, f.productID)
	require.NoError(t, err)
	require.Equal(t, int16(biz.ProductOnShelf), cached.Status)
	visible, err := products.GetProduct(f.ctx, user, f.productID)
	require.NoError(t, err)
	require.Equal(t, cached.ID, visible.ID)
	_, err = f.pool.Exec(f.ctx, `UPDATE products SET status=0 WHERE id=$1`, f.productID)
	require.NoError(t, err)
	cached, err = repo.GetProduct(f.ctx, f.productID)
	require.NoError(t, err)
	require.Equal(t, int16(biz.ProductOnShelf), cached.Status)

	for _, actor := range []biz.Actor{user, {ID: f.userID, Role: biz.RoleMerchant}, {ID: f.merchantID, Role: biz.RoleUser}} {
		visible, err = products.GetProduct(f.ctx, actor, f.productID)
		require.ErrorIs(t, err, biz.ErrProductNotFound)
		require.Nil(t, visible)
	}
	for _, actor := range []biz.Actor{merchant, admin} {
		visible, err = products.GetProduct(f.ctx, actor, f.productID)
		require.NoError(t, err)
		require.Equal(t, int16(biz.ProductOffShelf), visible.Status)
	}
	require.NoError(t, products.DeleteProduct(f.ctx, merchant, f.productID))
	_, err = products.GetProduct(f.ctx, admin, f.productID)
	require.ErrorIs(t, err, biz.ErrProductNotFound)
}
