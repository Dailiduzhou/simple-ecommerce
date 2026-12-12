//go:build integration

package data

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

type orderCoverSigner struct {
	biz.ObjectStorage
	calls int
}

func (s *orderCoverSigner) ReadURL(_ context.Context, ref biz.ObjectRef, _ time.Duration) (string, error) {
	s.calls++
	return fmt.Sprintf("https://images.test/%s?sign=%d", ref.Key, s.calls), nil
}

func TestOrderPreservesPrivateCoverIntegration(t *testing.T) {
	f := newCommunityFixture(t)
	ctx := f.ctx
	cover := f.asset(t, f.merchantID, "ready")
	t.Cleanup(func() {
		_, err := f.pool.Exec(ctx, "DELETE FROM order_items WHERE order_id IN (SELECT id FROM orders WHERE user_id=$1)", f.userID)
		require.NoError(t, err)
		_, err = f.pool.Exec(ctx, "DELETE FROM product_images WHERE product_id=$1", f.productID)
		require.NoError(t, err)
	})
	products := biz.NewProductUsecase(NewProductRepo(f.data, f.tx, log.DefaultLogger), log.DefaultLogger)
	replace := func(image biz.MediaInfo) {
		t.Helper()
		_, err := products.UpdateProduct(ctx, biz.Actor{ID: f.merchantID, Role: biz.RoleMerchant}, f.productID, f.categoryID, "managed", "10.00", "1", image, nil, "")
		require.NoError(t, err)
	}
	replace(biz.MediaInfo{MediaID: cover})
	asset, err := f.data.q.GetMediaAsset(ctx, cover)
	require.NoError(t, err)
	prefix := "https://images.test/" + asset.ObjectKey + "?sign="
	repo := NewOrderRepoWithJobs(f.data, f.tx, NewPaymentMQRepo(f.riverClient, log.DefaultLogger), integrationAuthConfig(), log.DefaultLogger)
	signer := &orderCoverSigner{}
	orders := biz.NewConfiguredOrderUsecase(repo, shippingIDGenerator{f.prefix}, biz.OrderPolicy{}, integrationAuthConfig(), signer, biz.MediaPolicy{ReadTTL: time.Minute}, log.DefaultLogger)
	checkout := shippingCheckout(f.correctnessFixture)
	order, err := orders.CreateOrder(ctx, checkout)
	require.NoError(t, err)
	require.Len(t, order.Items, 1)
	require.Equal(t, prefix+"1", order.Items[0].CoverImage)

	replace(biz.MediaInfo{OssURL: "https://external.test/new.png"})
	_, err = f.pool.Exec(ctx, "UPDATE media_assets SET expires_at=clock_timestamp()-interval '1 second', staging_cleaned=true WHERE id=$1", cover)
	require.NoError(t, err)
	_, err = f.media.Sweep(ctx)
	require.NoError(t, err)
	asset, err = f.data.q.GetMediaAsset(ctx, cover)
	require.NoError(t, err)
	require.Equal(t, "ready", asset.Status)
	_, err = f.media.Read(ctx, f.other, cover)
	require.Error(t, err)
	_, err = orders.GetOrder(ctx, order.ID, f.other)
	require.Error(t, err)
	require.Equal(t, 1, signer.calls)

	detail, err := orders.GetOrder(ctx, order.ID, f.actor)
	require.NoError(t, err)
	require.Equal(t, prefix+"2", detail.Items[0].CoverImage)
	replay, err := orders.CreateOrder(ctx, checkout)
	require.NoError(t, err)
	require.Equal(t, order.ID, replay.ID)
	require.Equal(t, prefix+"3", replay.Items[0].CoverImage)
	req := biz.ListOrdersReq{UserID: f.userID, Limit: 20}
	for _, suffix := range []string{"4", "5"} {
		page, _, err := orders.ListOrders(ctx, f.actor, &req)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, prefix+suffix, page[0].Items[0].CoverImage)
	}
	raw, _, err := repo.ListOrderPage(ctx, req)
	require.NoError(t, err)
	require.Empty(t, raw[0].Items[0].CoverImage)
	require.Equal(t, cover, raw[0].Items[0].CoverMediaID)
}
