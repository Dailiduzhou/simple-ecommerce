package biz

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	kratoserrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeCategoryRepo struct {
	createCategory func(ctx context.Context, parentID int64, name string, sortOrder int32) (*Category, error)
	deleteCategory func(ctx context.Context, id int64) error
	getCategory    func(ctx context.Context, id int64) (*Category, error)
	listSub        func(ctx context.Context, parentID int64) ([]Category, error)
	listTop        func(ctx context.Context) ([]Category, error)
	updateCategory func(ctx context.Context, id int64, name string, sortOrder int32) (*Category, error)
}

func (r *fakeCategoryRepo) CreateCategory(ctx context.Context, parentID int64, name string, sortOrder int32) (*Category, error) {
	return r.createCategory(ctx, parentID, name, sortOrder)
}

func (r *fakeCategoryRepo) DeleteCategory(ctx context.Context, id int64) error {
	return r.deleteCategory(ctx, id)
}

func (r *fakeCategoryRepo) GetCategory(ctx context.Context, id int64) (*Category, error) {
	return r.getCategory(ctx, id)
}

func (r *fakeCategoryRepo) ListSubCategories(ctx context.Context, parentID int64, limit, offset int32) ([]Category, error) {
	return r.listSub(ctx, parentID)
}

func (r *fakeCategoryRepo) ListTopCategories(ctx context.Context, limit, offset int32) ([]Category, error) {
	return r.listTop(ctx)
}

func (r *fakeCategoryRepo) UpdateCategory(ctx context.Context, id int64, name string, sortOrder int32) (*Category, error) {
	return r.updateCategory(ctx, id, name, sortOrder)
}

type fakeEventRepo struct {
	createEvent       func(ctx context.Context, name string, status int16, coverImage []MediaInfo, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error)
	deleteEvent       func(ctx context.Context, id int64) error
	getEvent          func(ctx context.Context, id int64) (*Event, error)
	listEvents        func(ctx context.Context, status *int32, limit int32, offset int32) ([]Event, error)
	updateEvent       func(ctx context.Context, id int64, name string, coverImage []MediaInfo, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error)
	updateEventStatus func(ctx context.Context, id int64, status int32) error
}

func (r *fakeEventRepo) CreateEvent(ctx context.Context, name string, status int16, coverImage []MediaInfo, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error) {
	return r.createEvent(ctx, name, status, coverImage, mediaAssets, description, startAt, endAt)
}

func (r *fakeEventRepo) DeleteEvent(ctx context.Context, id int64) error {
	return r.deleteEvent(ctx, id)
}

func (r *fakeEventRepo) GetEvent(ctx context.Context, id int64) (*Event, error) {
	return r.getEvent(ctx, id)
}

func (r *fakeEventRepo) ListEvents(ctx context.Context, status *int32, limit int32, offset int32) ([]Event, error) {
	return r.listEvents(ctx, status, limit, offset)
}

func (r *fakeEventRepo) UpdateEvent(ctx context.Context, id int64, name string, coverImage []MediaInfo, mediaAssets []MediaInfo, description string, startAt time.Time, endAt time.Time) (*Event, error) {
	return r.updateEvent(ctx, id, name, coverImage, mediaAssets, description, startAt, endAt)
}

func (r *fakeEventRepo) UpdateEventStatus(ctx context.Context, id int64, status int32) error {
	return r.updateEventStatus(ctx, id, status)
}

func TestCategoryUsecase_CreateCategory(t *testing.T) {
	repo := &fakeCategoryRepo{
		createCategory: func(ctx context.Context, parentID int64, name string, sortOrder int32) (*Category, error) {
			assert.Equal(t, int64(7), parentID)
			assert.Equal(t, "phones", name)
			assert.Equal(t, int32(10), sortOrder)
			return &Category{ID: 1, ParentID: parentID, Name: name, SortOrder: sortOrder}, nil
		},
		getCategory: func(ctx context.Context, id int64) (*Category, error) {
			assert.Equal(t, int64(7), id)
			return &Category{ID: 7}, nil
		},
	}
	uc := NewCategoryUsecase(repo, log.DefaultLogger)

	// The stored name is trimmed; the surrounding whitespace is not data.
	c, err := uc.CreateCategory(context.Background(), 7, " phones ", 10)
	require.NoError(t, err)
	assert.Equal(t, int64(1), c.ID)
	assert.Equal(t, int64(7), c.ParentID)
	assert.Equal(t, "phones", c.Name)
	assert.Equal(t, int32(10), c.SortOrder)
}

// A parent that does not exist is a 404, not the foreign-key 500 PostgreSQL
// would raise for the insert.
func TestCategoryUsecase_CreateCategoryWithMissingParent(t *testing.T) {
	repo := &fakeCategoryRepo{
		getCategory: func(context.Context, int64) (*Category, error) { return nil, nil },
		createCategory: func(context.Context, int64, string, int32) (*Category, error) {
			t.Fatal("an unknown parent must be rejected before the insert")
			return nil, nil
		},
	}
	uc := NewCategoryUsecase(repo, log.DefaultLogger)

	_, err := uc.CreateCategory(context.Background(), 7, "phones", 0)
	require.Error(t, err)
	assert.Equal(t, int32(404), kratoserrors.FromError(err).Code)

	_, err = uc.CreateCategory(context.Background(), -1, "phones", 0)
	require.Error(t, err)
	assert.Equal(t, int32(400), kratoserrors.FromError(err).Code)
}

// Blank, oversized and invalid names used to be stored as-is (the columns are
// only NOT NULL) or to surface as driver errors.
func TestCatalogNamesAreValidatedBeforeStorage(t *testing.T) {
	invalid := map[string]string{
		"empty":              "",
		"whitespace":         " \t\u3000",
		"NUL":                "a\x00b",
		"invalid UTF-8":      "a\xffb",
		"beyond both limits": strings.Repeat("字", 256),
	}
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	for name, value := range invalid {
		t.Run(name, func(t *testing.T) {
			categoryRepo := &fakeCategoryRepo{}
			categories := NewCategoryUsecase(categoryRepo, log.DefaultLogger)
			_, err := categories.CreateCategory(context.Background(), 0, value, 0)
			require.EqualValues(t, 400, kratoserrors.FromError(err).Code, "create category")
			_, err = categories.UpdateCategory(context.Background(), 1, value, 0)
			require.EqualValues(t, 400, kratoserrors.FromError(err).Code, "update category")

			events := NewEventUsecase(&fakeEventRepo{}, log.DefaultLogger)
			_, err = events.CreateEvent(context.Background(), value, 0, "", nil, "", start, start.Add(time.Hour))
			require.EqualValues(t, 400, kratoserrors.FromError(err).Code, "create event")
			_, err = events.UpdateEvent(context.Background(), 1, value, "", nil, "", start, start.Add(time.Hour))
			require.EqualValues(t, 400, kratoserrors.FromError(err).Code, "update event")
		})
	}
	// The limits are the column sizes: 100 runes for a category, 255 for an
	// event. Exactly at the limit is still stored.
	categories := NewCategoryUsecase(&fakeCategoryRepo{createCategory: func(context.Context, int64, string, int32) (*Category, error) {
		return &Category{ID: 1}, nil
	}}, log.DefaultLogger)
	_, err := categories.CreateCategory(context.Background(), 0, strings.Repeat("字", 101), 0)
	require.EqualValues(t, 400, kratoserrors.FromError(err).Code, "categories.name is VARCHAR(100)")
	_, err = categories.CreateCategory(context.Background(), 0, strings.Repeat("字", 100), 0)
	require.NoError(t, err)
	events := NewEventUsecase(&fakeEventRepo{createEvent: func(context.Context, string, int16, []MediaInfo, []MediaInfo, string, time.Time, time.Time) (*Event, error) {
		return &Event{ID: 1}, nil
	}}, log.DefaultLogger)
	_, err = events.CreateEvent(context.Background(), strings.Repeat("e", 255), 0, "", nil, "", start, start.Add(time.Hour))
	require.NoError(t, err)
}

func TestCategoryUsecase_ListCategories_Top(t *testing.T) {
	repo := &fakeCategoryRepo{
		listTop: func(ctx context.Context) ([]Category, error) {
			return []Category{{ID: 1, Name: "root"}}, nil
		},
		listSub: func(ctx context.Context, parentID int64) ([]Category, error) {
			t.Fatalf("ListSubCategories should not be called for top categories")
			return nil, nil
		},
	}
	uc := NewCategoryUsecase(repo, log.DefaultLogger)

	cs, err := uc.ListCategories(context.Background(), 0, 0, 0)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, int64(1), cs[0].ID)
}

func TestCategoryUsecase_ListCategories_Sub(t *testing.T) {
	repo := &fakeCategoryRepo{
		listTop: func(ctx context.Context) ([]Category, error) {
			t.Fatalf("ListTopCategories should not be called for sub categories")
			return nil, nil
		},
		listSub: func(ctx context.Context, parentID int64) ([]Category, error) {
			assert.Equal(t, int64(5), parentID)
			return []Category{{ID: 2, ParentID: parentID, Name: "cases"}}, nil
		},
	}
	uc := NewCategoryUsecase(repo, log.DefaultLogger)

	cs, err := uc.ListCategories(context.Background(), 5, 0, 0)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	assert.Equal(t, int64(5), cs[0].ParentID)
}

func TestCategoryUsecase_UpdateCategory(t *testing.T) {
	repo := &fakeCategoryRepo{
		updateCategory: func(ctx context.Context, id int64, name string, sortOrder int32) (*Category, error) {
			assert.Equal(t, int64(3), id)
			assert.Equal(t, "updated", name)
			assert.Equal(t, int32(6), sortOrder)
			return &Category{ID: id, Name: name, SortOrder: sortOrder}, nil
		},
	}
	uc := NewCategoryUsecase(repo, log.DefaultLogger)

	c, err := uc.UpdateCategory(context.Background(), 3, "updated", 6)
	require.NoError(t, err)
	assert.Equal(t, int64(3), c.ID)
	assert.Equal(t, "updated", c.Name)
	assert.Equal(t, int32(6), c.SortOrder)
}

func TestCategoryUsecase_DeleteCategory_PropagatesError(t *testing.T) {
	wantErr := errors.New("delete failed")
	repo := &fakeCategoryRepo{
		deleteCategory: func(ctx context.Context, id int64) error {
			assert.Equal(t, int64(8), id)
			return wantErr
		},
	}
	uc := NewCategoryUsecase(repo, log.DefaultLogger)

	err := uc.DeleteCategory(context.Background(), 8)
	assert.ErrorIs(t, err, wantErr)
}

func TestEventUsecase_CreateEvent(t *testing.T) {
	startAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	endAt := startAt.Add(2 * time.Hour)
	mediaAssets := []MediaInfo{{OssURL: "oss://events/banner.png", BucketName: "bucket"}}
	repo := &fakeEventRepo{
		createEvent: func(ctx context.Context, name string, status int16, coverImage []MediaInfo, gotMediaAssets []MediaInfo, description string, gotStartAt time.Time, gotEndAt time.Time) (*Event, error) {
			assert.Equal(t, "launch", name)
			assert.Equal(t, int16(0), status)
			assert.Equal(t, []MediaInfo{{OssURL: "https://cdn.test/cover.png"}}, coverImage)
			assert.Equal(t, mediaAssets, gotMediaAssets)
			assert.Equal(t, "new launch", description)
			assert.Equal(t, startAt, gotStartAt)
			assert.Equal(t, endAt, gotEndAt)
			return &Event{ID: 11, Name: name, Status: status}, nil
		},
	}
	uc := NewEventUsecase(repo, log.DefaultLogger)

	e, err := uc.CreateEvent(context.Background(), "launch", 0, "https://cdn.test/cover.png", mediaAssets, "new launch", startAt, endAt)
	require.NoError(t, err)
	assert.Equal(t, int64(11), e.ID)
}

func TestEventUsecase_ListEvents_ComputesOffset(t *testing.T) {
	repo := &fakeEventRepo{
		listEvents: func(ctx context.Context, status *int32, limit int32, offset int32) ([]Event, error) {
			assert.Equal(t, int32(1), *status)
			assert.Equal(t, int32(20), limit)
			assert.Equal(t, int32(40), offset)
			return []Event{{ID: 3, Name: "active"}}, nil
		},
	}
	uc := NewEventUsecase(repo, log.DefaultLogger)

	es, err := uc.ListEvents(context.Background(), ptrStatus(1), 20, 3)
	require.NoError(t, err)
	require.Len(t, es, 1)
	assert.Equal(t, int64(3), es[0].ID)
}

func TestEventUsecase_UpdateEvent(t *testing.T) {
	startAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	endAt := startAt.Add(2 * time.Hour)
	mediaAssets := []MediaInfo{{OssURL: "oss://events/banner.png", BucketName: "bucket"}}
	repo := &fakeEventRepo{
		updateEvent: func(ctx context.Context, id int64, name string, coverImage []MediaInfo, gotMediaAssets []MediaInfo, description string, gotStartAt time.Time, gotEndAt time.Time) (*Event, error) {
			assert.Equal(t, int64(7), id)
			assert.Equal(t, "launch", name)
			assert.Equal(t, []MediaInfo{{OssURL: "https://cdn.test/cover.png"}}, coverImage)
			assert.Equal(t, mediaAssets, gotMediaAssets)
			assert.Equal(t, "updated launch", description)
			assert.Equal(t, startAt, gotStartAt)
			assert.Equal(t, endAt, gotEndAt)
			return &Event{ID: id, Name: name}, nil
		},
	}
	uc := NewEventUsecase(repo, log.DefaultLogger)

	e, err := uc.UpdateEvent(context.Background(), 7, "launch", "https://cdn.test/cover.png", mediaAssets, "updated launch", startAt, endAt)
	require.NoError(t, err)
	assert.Equal(t, int64(7), e.ID)
	assert.Equal(t, "launch", e.Name)
}

func TestEventUsecase_UpdateEventStatus_PropagatesError(t *testing.T) {
	wantErr := errors.New("status failed")
	repo := &fakeEventRepo{
		updateEventStatus: func(ctx context.Context, id int64, status int32) error {
			assert.Equal(t, int64(9), id)
			assert.Equal(t, int32(2), status)
			return wantErr
		},
	}
	uc := NewEventUsecase(repo, log.DefaultLogger)

	err := uc.UpdateEventStatus(context.Background(), 9, 2)
	assert.ErrorIs(t, err, wantErr)
}

func TestEventUsecase_DeleteEvent_PropagatesError(t *testing.T) {
	wantErr := errors.New("delete failed")
	repo := &fakeEventRepo{
		deleteEvent: func(ctx context.Context, id int64) error {
			assert.Equal(t, int64(8), id)
			return wantErr
		},
	}
	uc := NewEventUsecase(repo, log.DefaultLogger)

	err := uc.DeleteEvent(context.Background(), 8)
	assert.ErrorIs(t, err, wantErr)
}

func ptrStatus(v int32) *int32 { return &v }

func TestProductDiscountValidation(t *testing.T) {
	for _, tc := range []struct {
		discount string
		valid    bool
	}{
		{"1", true}, {"1.00", true}, {"0.85", true}, {"0.01", true},
		{"0", false}, {"0.00", false}, {"-0.5", false}, {"1.01", false}, {"2", false},
		{"0.999", false}, {"0.001", false}, {"0.850", true},
	} {
		d, err := decimal.NewFromString(tc.discount)
		require.NoError(t, err)
		err = ProductDiscount(d)
		if tc.valid {
			require.NoError(t, err, tc.discount)
		} else {
			require.Error(t, err, tc.discount)
		}
	}
}

func TestEffectivePriceMinorHalfUpRounding(t *testing.T) {
	// 12.34 CNY at 85% = 10.489 -> half-up -> 10.49 (1049 minor units).
	e, err := EffectivePriceMinor(1234, decimal.RequireFromString("0.85"))
	require.NoError(t, err)
	require.Equal(t, int64(1049), e)
	// No discount is the identity.
	e, err = EffectivePriceMinor(1234, decimal.RequireFromString("1.00"))
	require.NoError(t, err)
	require.Equal(t, int64(1234), e)
	// Half a minor unit rounds away from zero: 5 * 0.1 = 0.5 -> 1.
	e, err = EffectivePriceMinor(5, decimal.RequireFromString("0.1"))
	require.NoError(t, err)
	require.Equal(t, int64(1), e)
	// A discount that rounds to zero stays zero; order creation rejects
	// non-positive totals with its own domain conflict.
	e, err = EffectivePriceMinor(1, decimal.RequireFromString("0.4"))
	require.NoError(t, err)
	require.Equal(t, int64(0), e)
	// Invalid inputs fail closed instead of guessing an amount.
	_, err = EffectivePriceMinor(1234, decimal.RequireFromString("0"))
	require.Error(t, err)
	_, err = EffectivePriceMinor(1234, decimal.RequireFromString("1.5"))
	require.Error(t, err)
	_, err = EffectivePriceMinor(-1, decimal.RequireFromString("1"))
	require.Error(t, err)
}

// The events_window_check constraint must surface as a 400 from the usecase
// instead of a 500 from PostgreSQL.
func TestEventUsecase_RejectsInvalidWindow(t *testing.T) {
	uc := NewEventUsecase(&fakeEventRepo{}, log.DefaultLogger)
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	for _, tt := range []struct {
		name           string
		startAt, endAt time.Time
	}{
		{"equal", start, start},
		{"reversed", start, start.Add(-time.Minute)},
		{"zero end", start, time.Time{}},
		{"zero start", time.Time{}, start},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := uc.CreateEvent(context.Background(), "launch", 0, "", nil, "", tt.startAt, tt.endAt)
			require.Error(t, err)
			require.Equal(t, int32(400), kratoserrors.FromError(err).Code)

			_, err = uc.UpdateEvent(context.Background(), 1, "launch", "", nil, "", tt.startAt, tt.endAt)
			require.Error(t, err)
			require.Equal(t, int32(400), kratoserrors.FromError(err).Code)
		})
	}
}
