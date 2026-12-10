package biz

import (
	"context"
	"testing"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

type reviewProducts struct {
	ProductRepo
	category int64
	merchant int64
	offShelf bool
	total    int64
}

func (r *reviewProducts) ListProductPage(_ context.Context, merchant, id int64, offShelf bool, _, _ int32) ([]Product, int64, error) {
	r.category, r.merchant, r.offShelf = id, merchant, offShelf
	return nil, r.total, nil
}
func TestReviewProductTotals(t *testing.T) {
	for _, category := range []int64{0, 9} {
		for _, total := range []int64{0, 25} {
			r := &reviewProducts{total: total}
			uc := NewProductUsecase(r, log.DefaultLogger)
			_, got, e := uc.ListProducts(context.Background(), 0, category, false, 10, 2)
			require.NoError(t, e)
			require.Equal(t, int32(total), got)
			require.Equal(t, category, r.category)
		}
	}
}

// The management view flag reaches the repository exactly as granted; the
// repository, not the usecase, is what drops it without a merchant scope.
func TestProductListingPassesManagementViewThrough(t *testing.T) {
	r := &reviewProducts{}
	uc := NewProductUsecase(r, log.DefaultLogger)
	_, _, err := uc.ListProducts(context.Background(), 7, 0, true, 10, 1)
	require.NoError(t, err)
	require.Equal(t, int64(7), r.merchant)
	require.True(t, r.offShelf)
}
