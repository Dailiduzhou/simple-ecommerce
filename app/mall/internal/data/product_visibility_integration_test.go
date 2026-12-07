//go:build integration

package data

import (
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/stretchr/testify/require"
)

// The public listing must never answer with an off-shelf product, whichever
// filter is or is not sent; only a merchant's management view sees them. Both
// views share the listing cache, so they are alternated to prove their keys
// cannot serve one another's rows.
func TestProductListingVisibilityIntegration(t *testing.T) {
	f := newCorrectnessFixture(t)
	var offShelfID int64
	require.NoError(t, f.pool.QueryRow(f.ctx, `
		INSERT INTO products (merchant_id, category_id, name, price_minor, stock, status, cover_image, media_assets)
		VALUES ($1, $2, 'off-shelf', 12345, 100, 0, '[]'::jsonb, '[]'::jsonb) RETURNING id`,
		f.merchantID, f.categoryID).Scan(&offShelfID))
	products := NewProductRepo(f.data, f.tx, log.DefaultLogger)
	ids := func(rows []biz.Product) []int64 {
		out := make([]int64, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.ID)
		}
		return out
	}
	for _, tc := range []struct {
		name                   string
		merchant, category     int64
		manage, expectOffShelf bool
	}{
		{"merchant management view", f.merchantID, 0, true, true},
		{"public listing", 0, 0, false, false},
		{"merchant management view again", f.merchantID, 0, true, true},
		{"public listing filtered by the merchant", f.merchantID, 0, false, false},
		{"public listing by category", 0, f.categoryID, false, false},
		{"management view by category", f.merchantID, f.categoryID, true, true},
		{"management flag without a merchant scope", 0, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, total, err := products.ListProductPage(f.ctx, tc.merchant, tc.category, tc.manage, 100, 0)
			require.NoError(t, err)
			require.Len(t, rows, int(total))
			require.Contains(t, ids(rows), f.productID, "the on-shelf product is listed in every view")
			if tc.expectOffShelf {
				require.Contains(t, ids(rows), offShelfID)
			} else {
				require.NotContains(t, ids(rows), offShelfID, "an off-shelf product must not be listed")
			}
		})
	}
	// The management view differs from the same public query by exactly the
	// off-shelf row, and taking it on and off sale moves it across views.
	_, public, err := products.ListProductPage(f.ctx, f.merchantID, 0, false, 100, 0)
	require.NoError(t, err)
	_, management, err := products.ListProductPage(f.ctx, f.merchantID, 0, true, 100, 0)
	require.NoError(t, err)
	require.Equal(t, public+1, management)

	require.NoError(t, products.UpdateProductStatus(f.ctx, offShelfID, 1))
	rows, _, err := products.ListProductPage(f.ctx, 0, 0, false, 100, 0)
	require.NoError(t, err)
	require.Contains(t, ids(rows), offShelfID, "a product put on sale must appear in the public listing")
	require.NoError(t, products.UpdateProductStatus(f.ctx, offShelfID, 0))
	rows, _, err = products.ListProductPage(f.ctx, 0, 0, false, 100, 0)
	require.NoError(t, err)
	require.NotContains(t, ids(rows), offShelfID, "taking it off sale must remove it again")
}
