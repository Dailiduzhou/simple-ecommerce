package data

import (
	"context"
	"testing"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	mockdb "github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db/mock"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/golang/mock/gomock"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCategoryRepo_GetCategory_CacheHit(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockCategory := db.Category{
		ID:        1,
		Name:      "phones",
		SortOrder: 10,
	}

	mockQ.EXPECT().
		GetCategory(gomock.Any(), int64(1)).
		Times(1).
		Return(mockCategory, nil)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)

	c1, err := repo.GetCategory(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, int64(1), c1.ID)
	assert.Equal(t, "phones", c1.Name)
	assert.Equal(t, int32(10), c1.SortOrder)

	c2, err := repo.GetCategory(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, int64(1), c2.ID)
	assert.Equal(t, "phones", c2.Name)
	assert.Equal(t, int32(10), c2.SortOrder)
}

func TestCategoryRepo_GetCategory_NotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockQ.EXPECT().
		GetCategory(gomock.Any(), int64(404)).
		Times(1).
		Return(db.Category{}, pgx.ErrNoRows)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)

	c, err := repo.GetCategory(context.Background(), 404)
	require.NoError(t, err)
	assert.Nil(t, c)
}

func TestCategoryRepo_CreateCategory_InvalidatesListCache(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)
	repo.setListCache(context.Background(), versionedKeyForTest(t, d, redisKey(categoryListCacheKey(0, 20, 0), "g", 0)), []biz.Category{
		{ID: 99, Name: "stale"},
	})

	mockQ.EXPECT().
		CreateCategory(gomock.Any(), db.CreateCategoryParams{
			ParentID:  pgtype.Int8{Valid: false},
			Name:      "phones",
			SortOrder: 10,
		}).
		Times(1).
		Return(db.Category{
			ID:        1,
			Name:      "phones",
			SortOrder: 10,
		}, nil)

	mockQ.EXPECT().
		ListTopCategories(gomock.Any(), db.ListTopCategoriesParams{Limit: 20}).
		Times(1).
		Return([]db.Category{
			{ID: 1, Name: "phones", SortOrder: 10},
		}, nil)

	c, err := repo.CreateCategory(context.Background(), 0, "phones", 10)
	require.NoError(t, err)
	assert.Equal(t, int64(1), c.ID)

	cs, err := repo.ListTopCategories(context.Background(), 20, 0)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, int64(1), cs[0].ID)
	assert.Equal(t, "phones", cs[0].Name)
}

func TestCategoryRepo_ListSubCategories_CacheHit(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)
	repo.setListCache(context.Background(), versionedKeyForTest(t, d, redisKey(categoryListCacheKey(2, 20, 0), "g", 0)), []biz.Category{
		{ID: 3, ParentID: 2, Name: "cases", SortOrder: 1},
	})

	cs, err := repo.ListSubCategories(context.Background(), 2, 20, 0)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, int64(3), cs[0].ID)
	assert.Equal(t, int64(2), cs[0].ParentID)
	assert.Equal(t, "cases", cs[0].Name)
}

func TestCategoryRepo_UpdateCategory_InvalidatesParentListCache(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)
	repo.setCache(context.Background(), versionedKeyForTest(t, d, redisKey("category", 3, "g", 0)), &biz.Category{
		ID:        3,
		ParentID:  2,
		Name:      "old",
		SortOrder: 1,
	})
	repo.setListCache(context.Background(), versionedKeyForTest(t, d, redisKey(categoryListCacheKey(2, 20, 0), "g", 0)), []biz.Category{
		{ID: 99, ParentID: 2, Name: "stale"},
	})

	mockQ.EXPECT().
		UpdateCategory(gomock.Any(), db.UpdateCategoryParams{
			ID:        3,
			Name:      "new",
			SortOrder: 4,
		}).
		Times(1).
		Return(db.Category{
			ID:        3,
			ParentID:  pgtype.Int8{Int64: 2, Valid: true},
			Name:      "new",
			SortOrder: 4,
		}, nil)

	mockQ.EXPECT().
		GetCategory(gomock.Any(), int64(3)).
		Times(1).
		Return(db.Category{
			ID:        3,
			ParentID:  pgtype.Int8{Int64: 2, Valid: true},
			Name:      "new",
			SortOrder: 4,
		}, nil)

	mockQ.EXPECT().
		ListSubCategories(gomock.Any(), db.ListSubCategoriesParams{ParentID: pgtype.Int8{Int64: 2, Valid: true}, Limit: 20}).
		Times(1).
		Return([]db.Category{
			{
				ID:        3,
				ParentID:  pgtype.Int8{Int64: 2, Valid: true},
				Name:      "new",
				SortOrder: 4,
			},
		}, nil)

	c, err := repo.UpdateCategory(context.Background(), 3, "new", 4)
	require.NoError(t, err)
	assert.Equal(t, "new", c.Name)

	cached, err := repo.GetCategory(context.Background(), 3)
	require.NoError(t, err)
	assert.Equal(t, "new", cached.Name)
	assert.Equal(t, int32(4), cached.SortOrder)

	cs, err := repo.ListSubCategories(context.Background(), 2, 20, 0)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, "new", cs[0].Name)
}

func TestCategoryRepo_DeleteCategory_ClearsCachesWhenUnused(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)
	repo.setCache(context.Background(), versionedKeyForTest(t, d, redisKey("category", 3, "g", 0)), &biz.Category{ID: 3, ParentID: 2, Name: "leaf"})
	repo.setListCache(context.Background(), versionedKeyForTest(t, d, redisKey(categoryListCacheKey(2, 20, 0), "g", 0)), []biz.Category{{ID: 3, ParentID: 2, Name: "stale"}})

	// One statement performs the dependency checks and the delete.
	mockQ.EXPECT().
		DeleteCategoryIfUnused(gomock.Any(), int64(3)).
		Times(1).
		Return(int64(1), nil)

	require.NoError(t, repo.DeleteCategory(context.Background(), 3))

	// Superseded generations stay in Redis until their TTL expires, but every
	// generation a reader consults has advanced past them.
	ctx := context.Background()
	for _, key := range []string{categoryGenerationKey(3), categoryListGenerationKey} {
		assert.Equal(t, "1", d.rdb.Get(ctx, cacheGenerationStorageKey(key)).Val(), key)
	}
	assert.Equal(t, int64(0), d.rdb.Exists(ctx, versionedKeyForTest(t, d, redisKey("category", 3, "g", 1))).Val())
}

// Refusing to delete a category that still has children or products is the
// "closed loop" behaviour: no silent ON DELETE SET NULL reparenting and no
// foreign-key 500.
func TestCategoryRepo_DeleteCategory_RefusesWhenReferenced(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)
	ctx := context.Background()

	mockQ.EXPECT().DeleteCategoryIfUnused(gomock.Any(), int64(3)).Return(int64(0), nil)
	mockQ.EXPECT().GetCategory(gomock.Any(), int64(3)).Return(db.Category{ID: 3}, nil)
	mockQ.EXPECT().CountCategoryProductReferences(gomock.Any(), int64(3)).Return(int64(0), nil)
	mockQ.EXPECT().CountSubCategories(gomock.Any(), pgtype.Int8{Int64: 3, Valid: true}).Return(int64(2), nil)

	d := newTestData(t, mockQ, mr)
	repo := NewCategoryRepo(d, log.DefaultLogger)
	require.ErrorIs(t, repo.DeleteCategory(ctx, 3), biz.ErrCategoryHasChildren)
	assert.Equal(t, int64(0), d.rdb.Exists(ctx, cacheGenerationStorageKey(categoryGenerationKey(3))).Val(), "a refused delete must not invalidate caches")
}

func TestCategoryRepo_DeleteCategory_RefusesWhenProductsReferenceIt(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockQ.EXPECT().DeleteCategoryIfUnused(gomock.Any(), int64(3)).Return(int64(0), nil)
	mockQ.EXPECT().GetCategory(gomock.Any(), int64(3)).Return(db.Category{ID: 3}, nil)
	mockQ.EXPECT().CountCategoryProductReferences(gomock.Any(), int64(3)).Return(int64(4), nil)

	repo := NewCategoryRepo(newTestData(t, mockQ, mr), log.DefaultLogger)
	require.ErrorIs(t, repo.DeleteCategory(context.Background(), 3), biz.ErrCategoryHasProducts)
}

// A parent deleted between the usecase's existence check and this insert
// still trips the foreign key; that race is the same not-found answer.
func TestCategoryRepo_CreateCategory_MapsDeletedParentRace(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	q.EXPECT().CreateCategory(gomock.Any(), gomock.Any()).Return(db.Category{}, &pgconn.PgError{
		Code: "23503", ConstraintName: "fk_category_parent",
	})
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewCategoryRepo(d, log.DefaultLogger)
	_, err := repo.CreateCategory(context.Background(), 3, "orphan", 0)
	require.ErrorIs(t, err, biz.ErrCategoryNotFound)
	require.Zero(t, d.rdb.Exists(context.Background(), cacheGenerationStorageKey(categoryListGenerationKey)).Val(), "a failed insert must not advance the list generation")
}

func TestCategoryRepo_DeleteCategory_ReportsMissingCategory(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockQ.EXPECT().DeleteCategoryIfUnused(gomock.Any(), int64(404)).Return(int64(0), nil)
	mockQ.EXPECT().GetCategory(gomock.Any(), int64(404)).Return(db.Category{}, pgx.ErrNoRows)

	repo := NewCategoryRepo(newTestData(t, mockQ, mr), log.DefaultLogger)
	require.ErrorIs(t, repo.DeleteCategory(context.Background(), 404), biz.ErrCategoryNotFound)
}

// A product inserted after the single-statement check still trips the foreign
// key; that race must surface as the same business conflict.
func TestCategoryRepo_DeleteCategory_MapsForeignKeyRace(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockQ.EXPECT().DeleteCategoryIfUnused(gomock.Any(), int64(3)).Return(int64(0), &pgconn.PgError{
		Code: "23503", ConstraintName: "fk_product_category",
	})

	repo := NewCategoryRepo(newTestData(t, mockQ, mr), log.DefaultLogger)
	require.ErrorIs(t, repo.DeleteCategory(context.Background(), 3), biz.ErrCategoryHasProducts)
}
