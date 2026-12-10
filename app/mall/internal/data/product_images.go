package data

import (
	"context"
	"encoding/json"

	mediav1 "github.com/Dailiduzhou/simple-ecommerce/api/media/v1"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
)

type productImages struct {
	cover, gallery []biz.MediaInfo
}

// Media row locks serialize binding against post writes, other products and
// cleanup. The authoritative metadata comes from the verified upload, not the
// client. Catalog JSON and caches contain only stable IDs, never signed URLs.
func prepareProductImages(ctx context.Context, q db.Querier, merchantID, productID int64, cover, gallery []biz.MediaInfo) (productImages, error) {
	images := productImages{cover, gallery}
	ids := make([]int64, 0, len(cover)+len(gallery))
	for _, group := range [][]biz.MediaInfo{cover, gallery} {
		for _, image := range group {
			if image.MediaID > 0 {
				ids = append(ids, image.MediaID)
			}
		}
	}
	if len(ids) == 0 {
		return images, nil
	}
	if _, err := q.LockMediaAssets(ctx, ids); err != nil {
		return productImages{}, err
	}
	candidates, err := q.GetProductImageCandidates(ctx, db.GetProductImageCandidatesParams{
		Ids: ids, MerchantID: communityID(merchantID), ProductID: productID,
	})
	if err != nil {
		return productImages{}, err
	}
	if len(candidates) != len(ids) {
		return productImages{}, mediav1.ErrorMediaNotReady("product images must be distinct, ready, available uploads owned by the merchant")
	}
	byID := make(map[int64]biz.MediaInfo, len(candidates))
	for _, row := range candidates {
		byID[row.ID] = biz.MediaInfo{MediaID: row.ID, ContentType: row.ContentType, Size: row.SizeBytes}
	}
	canonical := func(group []biz.MediaInfo) []biz.MediaInfo {
		out := append([]biz.MediaInfo(nil), group...)
		for i, image := range out {
			if image.MediaID > 0 {
				out[i] = byID[image.MediaID]
			}
		}
		return out
	}
	return productImages{canonical(cover), canonical(gallery)}, nil
}

func (i productImages) marshal() (cover, gallery []byte, err error) {
	cover, err = json.Marshal(i.cover)
	if err != nil {
		return nil, nil, err
	}
	gallery, err = json.Marshal(i.gallery)
	return
}

// The product row is locked (or has just been inserted). Replaced images lose
// their binding and become eligible for the usual expiry/cleanup sweep again.
func (i productImages) bind(ctx context.Context, q db.Querier, productID int64) error {
	bind := func(image biz.MediaInfo, slot int) error {
		if image.MediaID == 0 {
			return nil
		}
		return q.BindProductImage(ctx, db.BindProductImageParams{ProductID: productID, MediaID: image.MediaID, Slot: int32(slot)})
	}
	if len(i.cover) > 0 {
		if err := bind(i.cover[0], 0); err != nil {
			return err
		}
	}
	for position, image := range i.gallery {
		if err := bind(image, position+1); err != nil {
			return err
		}
	}
	return nil
}
