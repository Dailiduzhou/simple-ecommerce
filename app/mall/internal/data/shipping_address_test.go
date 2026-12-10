package data

import (
	"context"
	"testing"

	mallv1 "github.com/Dailiduzhou/simple-ecommerce/api/mall/v1"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	mockdb "github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db/mock"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/golang/mock/gomock"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

type testTxManager struct{ q db.Querier }

func (t testTxManager) InTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(context.WithValue(ctx, ctxTxKey{}, t.q))
}

// InTxSnapshot mirrors InTx: unit tests inject the querier directly.
func (t testTxManager) InTxSnapshot(ctx context.Context, fn func(context.Context) error) error {
	return t.InTx(ctx, fn)
}

func TestShippingAddressCacheCannotCrossOwners(t *testing.T) {
	ctrl := gomock.NewController(t)
	q := mockdb.NewMockQuerier(ctrl)
	redisServer := miniredis.RunT(t)
	d := newTestData(t, q, redisServer)
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	repo.setCache(context.Background(), versionedKeyForTest(t, d, redisKey(shippingAddressCacheKey(2, 9), "g", 0)), &biz.ShippingAddress{ID: 9, UserID: 1})
	address, err := repo.GetShippingAddress(context.Background(), 9, 2)
	require.True(t, mallv1.IsShippingAddressNotFound(err))
	require.Nil(t, address)
}

func TestShippingAddressNotFoundReturnsExplicitErrorNotTypedNil(t *testing.T) {
	ctrl := gomock.NewController(t)
	q := mockdb.NewMockQuerier(ctrl)
	redisServer := miniredis.RunT(t)
	q.EXPECT().GetShippingAddress(gomock.Any(), db.GetShippingAddressParams{ID: 9, UserID: 2}).Return(db.ShippingAddress{}, pgx.ErrNoRows)
	d := newTestData(t, q, redisServer)
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	address, err := repo.GetShippingAddress(context.Background(), 9, 2)
	require.True(t, mallv1.IsShippingAddressNotFound(err))
	require.Nil(t, address)
}

func TestSetDefaultShippingAddressIsAtomicAndInvalidatesBothDetails(t *testing.T) {
	ctrl := gomock.NewController(t)
	q := mockdb.NewMockQuerier(ctrl)
	redisServer := miniredis.RunT(t)
	gomock.InOrder(
		q.EXPECT().LockUserForAddress(gomock.Any(), int64(2)).Return(int64(2), nil),
		q.EXPECT().GetShippingAddressForUpdate(gomock.Any(), db.GetShippingAddressForUpdateParams{ID: 9, UserID: 2}).Return(db.ShippingAddress{ID: 9, UserID: 2}, nil),
		q.EXPECT().GetDefaultShippingAddress(gomock.Any(), int64(2)).Return(db.ShippingAddress{ID: 8, UserID: 2, IsDefault: true}, nil),
		q.EXPECT().ClearDefaultShippingAddress(gomock.Any(), int64(2)).Return(nil),
		q.EXPECT().SetDefaultShippingAddress(gomock.Any(), db.SetDefaultShippingAddressParams{ID: 9, UserID: 2}).Return(int64(1), nil),
	)
	d := newTestData(t, q, redisServer)
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	repo.setCache(context.Background(), versionedKeyForTest(t, d, redisKey(shippingAddressCacheKey(2, 8), "g", 0)), &biz.ShippingAddress{ID: 8, UserID: 2})
	repo.setCache(context.Background(), versionedKeyForTest(t, d, redisKey(shippingAddressCacheKey(2, 9), "g", 0)), &biz.ShippingAddress{ID: 9, UserID: 2})
	require.NoError(t, repo.SetDefaultShippingAddress(context.Background(), 9, 2))
	// Both details and the list moved to a new generation, so the previously
	// cached values can no longer be served.
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(shippingAddressGenerationKey(2, 8))).Val())
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(shippingAddressGenerationKey(2, 9))).Val())
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(shippingAddressListGenerationKey(2))).Val())
}

func TestSetDefaultShippingAddressMissingTargetDoesNotClearDefault(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	gomock.InOrder(
		q.EXPECT().LockUserForAddress(gomock.Any(), int64(2)).Return(int64(2), nil),
		q.EXPECT().GetShippingAddressForUpdate(gomock.Any(), db.GetShippingAddressForUpdateParams{ID: 9, UserID: 2}).Return(db.ShippingAddress{}, pgx.ErrNoRows),
	)
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	require.ErrorIs(t, repo.SetDefaultShippingAddress(context.Background(), 9, 2), biz.ErrShippingAddressNotFound)
	require.Zero(t, d.rdb.Exists(context.Background(), cacheGenerationStorageKey(shippingAddressListGenerationKey(2))).Val())
}

func TestSetDefaultShippingAddressZeroRowsReturnsErrorWithoutInvalidation(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	gomock.InOrder(
		q.EXPECT().LockUserForAddress(gomock.Any(), int64(2)).Return(int64(2), nil),
		q.EXPECT().GetShippingAddressForUpdate(gomock.Any(), db.GetShippingAddressForUpdateParams{ID: 9, UserID: 2}).Return(db.ShippingAddress{ID: 9, UserID: 2}, nil),
		q.EXPECT().GetDefaultShippingAddress(gomock.Any(), int64(2)).Return(db.ShippingAddress{ID: 8, UserID: 2, IsDefault: true}, nil),
		q.EXPECT().ClearDefaultShippingAddress(gomock.Any(), int64(2)).Return(nil),
		q.EXPECT().SetDefaultShippingAddress(gomock.Any(), db.SetDefaultShippingAddressParams{ID: 9, UserID: 2}).Return(int64(0), nil),
	)
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	require.ErrorIs(t, repo.SetDefaultShippingAddress(context.Background(), 9, 2), biz.ErrShippingAddressNotFound)
	for _, key := range []string{shippingAddressGenerationKey(2, 8), shippingAddressGenerationKey(2, 9), shippingAddressListGenerationKey(2)} {
		require.Zero(t, d.rdb.Exists(context.Background(), cacheGenerationStorageKey(key)).Val(), "failed writes must not invalidate %s", key)
	}
}

func TestCreateShippingAddressLocksUserBeforeCounting(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	gomock.InOrder(
		q.EXPECT().LockUserForAddress(gomock.Any(), int64(2)).Return(int64(2), nil),
		q.EXPECT().CountShippingAddressesByUser(gomock.Any(), int64(2)).Return(int64(0), nil),
		q.EXPECT().CreateShippingAddress(gomock.Any(), db.CreateShippingAddressParams{UserID: 2, ReceiverName: "receiver", ReceiverPhoneHash: "hash", ReceiverPhoneEncrypt: "cipher", Province: "p", City: "c", District: "d", DetailAddress: "detail", AddressTag: pgtype.Text{}}).Return(db.ShippingAddress{ID: 9, UserID: 2}, nil),
	)
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	address, err := repo.CreateShippingAddress(context.Background(), 2, "receiver", "hash", "cipher", "p", "c", "d", "detail", "", false)
	require.NoError(t, err)
	require.Equal(t, int64(9), address.ID)
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(shippingAddressListGenerationKey(2))).Val())
}

// The count is read under the same user lock as default switches and deletes,
// so concurrent creates cannot all pass the cap at once.
func TestCreateShippingAddressEnforcesPerUserCap(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	gomock.InOrder(
		q.EXPECT().LockUserForAddress(gomock.Any(), int64(2)).Return(int64(2), nil),
		q.EXPECT().CountShippingAddressesByUser(gomock.Any(), int64(2)).Return(biz.MaxShippingAddressesPerUser, nil),
	)
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	_, err := repo.CreateShippingAddress(context.Background(), 2, "receiver", "hash", "cipher", "p", "c", "d", "detail", "", true)
	require.ErrorIs(t, err, biz.ErrShippingAddressLimit)
	require.Zero(t, d.rdb.Exists(context.Background(), cacheGenerationStorageKey(shippingAddressListGenerationKey(2))).Val(), "a refused write must not invalidate caches")
}

// UPDATE ... RETURNING that matches no row used to surface pgx.ErrNoRows as a
// 500 with the driver text; the address is simply gone.
func TestUpdateShippingAddressMissingRowIsNotFound(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	q.EXPECT().UpdateShippingAddress(gomock.Any(), gomock.Any()).Return(db.ShippingAddress{}, pgx.ErrNoRows)
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewShippingAddressRepo(d, nil, log.DefaultLogger)
	address, err := repo.UpdateShippingAddress(context.Background(), 9, 2, "receiver", "hash", "cipher", "p", "c", "d", "detail", "")
	require.ErrorIs(t, err, biz.ErrShippingAddressNotFound)
	require.Nil(t, address)
	require.Zero(t, d.rdb.Exists(context.Background(), cacheGenerationStorageKey(shippingAddressListGenerationKey(2))).Val())
}

func TestDeleteShippingAddressLocksUserBeforeAddress(t *testing.T) {
	q := mockdb.NewMockQuerier(gomock.NewController(t))
	gomock.InOrder(
		q.EXPECT().LockUserForAddress(gomock.Any(), int64(2)).Return(int64(2), nil),
		q.EXPECT().DeleteShippingAddress(gomock.Any(), db.DeleteShippingAddressParams{ID: 9, UserID: 2}).Return(nil),
	)
	d := newTestData(t, q, miniredis.RunT(t))
	repo := NewShippingAddressRepo(d, testTxManager{q: q}, log.DefaultLogger)
	require.NoError(t, repo.DeleteShippingAddress(context.Background(), 9, 2))
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(shippingAddressGenerationKey(2, 9))).Val())
	require.Equal(t, "1", d.rdb.Get(context.Background(), cacheGenerationStorageKey(shippingAddressListGenerationKey(2))).Val())
}
