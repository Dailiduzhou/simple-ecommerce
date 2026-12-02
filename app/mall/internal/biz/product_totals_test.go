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
	total    int64
}

func (r *reviewProducts) ListProductPage(_ context.Context, _, id int64, _, _ int32) ([]Product, int64, error) {
	r.category = id
	return nil, r.total, nil
}
func TestReviewProductTotals(t *testing.T) {
	for _, category := range []int64{0, 9} {
		for _, total := range []int64{0, 25} {
			r := &reviewProducts{total: total}
			uc := NewProductUsecase(r, log.DefaultLogger)
			_, got, e := uc.ListProducts(context.Background(), 0, category, 10, 2)
			require.NoError(t, e)
			require.Equal(t, int32(total), got)
			require.Equal(t, category, r.category)
		}
	}
}
