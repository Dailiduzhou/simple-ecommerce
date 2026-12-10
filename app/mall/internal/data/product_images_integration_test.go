//go:build integration

package data

import (
	"testing"

	mediav1 "github.com/Dailiduzhou/simple-ecommerce/api/media/v1"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

func TestProductImagesIntegration(t *testing.T) {
	f := newCommunityFixture(t)
	ctx := f.ctx
	repo := NewProductRepo(f.data, f.tx, log.DefaultLogger)
	products := biz.NewProductUsecase(repo, log.DefaultLogger)
	merchant := biz.Actor{ID: f.merchantID, Role: biz.RoleMerchant}
	admin := biz.Actor{ID: f.other.ID, Role: biz.RoleAdmin}
	cover := f.asset(t, merchant.ID, "ready")
	gallery := f.asset(t, merchant.ID, "ready")
	foreign := f.asset(t, f.other.ID, "ready")
	pending := f.asset(t, merchant.ID, "pending")
	postImage := f.asset(t, merchant.ID, "ready")
	f.post(t, merchant, postImage)
	expired := f.asset(t, merchant.ID, "ready")
	expire := func(ids ...int64) {
		_, err := f.pool.Exec(ctx, `UPDATE media_assets SET expires_at=clock_timestamp()-interval '1 second' WHERE id=ANY($1::bigint[])`, ids)
		require.NoError(t, err)
	}
	expire(expired)

	update := func(id int64, name string, cover biz.MediaInfo, gallery []biz.MediaInfo) (*biz.Product, error) {
		return products.UpdateProduct(ctx, merchant, id, f.categoryID, name, "10.00", "1", cover, gallery, "")
	}
	product, err := products.CreateProduct(ctx, merchant, 0, f.categoryID, "managed images", "10.00", "1", 5, 1,
		biz.MediaInfo{MediaID: cover, OssURL: "https://client.test/ignored"},
		[]biz.MediaInfo{{OssURL: "https://external.test/image.png"}, {MediaID: gallery, Size: 12, ContentType: "image/jpeg"}}, "")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.pool.Exec(ctx, `DELETE FROM products WHERE id=$1 OR id=$2`, product.ID, f.productID)
		require.NoError(t, err)
	})
	require.Equal(t, []biz.MediaInfo{{MediaID: cover, ContentType: "image/png", Size: 100}}, product.CoverImage)
	require.Equal(t, []biz.MediaInfo{{OssURL: "https://external.test/image.png"}, {MediaID: gallery, ContentType: "image/png", Size: 100}}, product.MediaAssets)

	for _, badID := range []int64{foreign, pending, postImage, expired, gallery, expired + 100000} {
		_, err := update(f.productID, "must not save", biz.MediaInfo{MediaID: badID}, nil)
		require.True(t, mediav1.IsMediaNotReady(err), "asset %d: %v", badID, err)
	}
	_, err = update(product.ID, "must not save", biz.MediaInfo{MediaID: foreign}, nil)
	require.True(t, mediav1.IsMediaNotReady(err), "%v", err)
	unchanged, err := products.GetProduct(ctx, f.actor, product.ID)
	require.NoError(t, err)
	require.Equal(t, product.Name, unchanged.Name)
	require.Equal(t, product.CoverImage, unchanged.CoverImage)
	require.Equal(t, product.MediaAssets, unchanged.MediaAssets)
	_, err = f.posts.Create(ctx, merchant, biz.PostInput{Title: "duplicate", Content: "test", ImageIDs: []int64{gallery}})
	require.True(t, mediav1.IsMediaNotReady(err), "%v", err)

	expire(cover, gallery)
	_, err = f.media.Sweep(ctx)
	require.NoError(t, err)
	assertStatus := func(id int64, want string) {
		asset, err := f.data.DB(ctx).GetMediaAsset(ctx, id)
		require.NoError(t, err)
		require.Equal(t, want, asset.Status)
	}
	assertStatus(cover, "ready")
	assertStatus(gallery, "ready")
	asset, err := f.data.DB(ctx).GetMediaAsset(ctx, gallery)
	require.NoError(t, err)
	require.True(t, asset.StagingCleanupAt.Valid, "expired bound images still need staging cleanup")
	_, err = f.media.Read(ctx, f.actor, gallery)
	require.NoError(t, err)

	require.NoError(t, products.UpdateProductStatus(ctx, merchant, product.ID, 0))
	_, err = f.media.Read(ctx, f.actor, gallery)
	require.True(t, mediav1.IsMediaNotFound(err), "%v", err)
	for _, viewer := range []biz.Actor{merchant, admin} {
		_, err = f.media.Read(ctx, viewer, gallery)
		require.NoError(t, err)
	}

	// Retain an expired binding while moving it from gallery to cover.
	updated, err := update(product.ID, "new cover", biz.MediaInfo{MediaID: gallery}, nil)
	require.NoError(t, err)
	require.Equal(t, gallery, updated.CoverImage[0].MediaID)
	require.Empty(t, updated.MediaAssets)
	_, err = f.media.Sweep(ctx)
	require.NoError(t, err)
	assertStatus(cover, "deleting")
	assertStatus(gallery, "ready")

	require.NoError(t, products.DeleteProduct(ctx, admin, product.ID))
	_, err = f.media.Read(ctx, admin, gallery)
	require.True(t, mediav1.IsMediaNotFound(err), "%v", err)
	_, err = f.media.Sweep(ctx)
	require.NoError(t, err)
	assertStatus(gallery, "deleting")
}

func TestProductImageConcurrentBindingIntegration(t *testing.T) {
	f := newCommunityFixture(t)
	products := biz.NewProductUsecase(NewProductRepo(f.data, f.tx, log.DefaultLogger), log.DefaultLogger)
	merchant := biz.Actor{ID: f.merchantID, Role: biz.RoleMerchant}
	id := f.asset(t, merchant.ID, "ready")
	t.Cleanup(func() {
		_, err := f.pool.Exec(f.ctx, `DELETE FROM products WHERE category_id=$1`, f.categoryID)
		require.NoError(t, err)
	})
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := products.CreateProduct(f.ctx, merchant, 0, f.categoryID, "concurrent", "1", "1", 1, 1, biz.MediaInfo{MediaID: id}, nil, "")
			results <- err
		}()
	}
	close(start)
	err1, err2 := <-results, <-results
	if err1 == nil {
		err1, err2 = err2, err1
	}
	require.NoError(t, err2)
	require.True(t, mediav1.IsMediaNotReady(err1), "%v", err1)
	var count int
	require.NoError(t, f.pool.QueryRow(f.ctx, `SELECT count(*) FROM products WHERE category_id=$1 AND name='concurrent'`, f.categoryID).Scan(&count))
	require.Equal(t, 1, count)
}
