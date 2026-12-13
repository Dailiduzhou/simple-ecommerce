package data

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	mockdb "github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db/mock"
	"github.com/alicebob/miniredis/v2"

	"github.com/golang/mock/gomock"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testDBEvent(id int64) db.ScheduledEvent {
	startAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	endAt := startAt.Add(2 * time.Hour)
	now := startAt.Add(-24 * time.Hour)
	return db.ScheduledEvent{
		ID:          id,
		Name:        "launch",
		Status:      1,
		StartAt:     pgtype.Timestamptz{Time: startAt, Valid: true},
		EndAt:       pgtype.Timestamptz{Time: endAt, Valid: true},
		CoverImage:  []byte(`[{"OssURL":"https://cdn.test/cover.png"}]`),
		MediaAssets: []byte(`[{"OssURL":"oss://events/banner.png","BucketName":"bucket","ObjectKey":"events/banner.png","ContentType":"image/png","Size":123}]`),
		Description: pgtype.Text{String: "new launch", Valid: true},
		CreatedAt:   pgtype.Timestamptz{Time: now, Valid: true},
		UpdatedAt:   pgtype.Timestamptz{Time: now, Valid: true},
	}
}

func TestEventRepo_GetEvent_NotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockQ.EXPECT().
		GetEvent(gomock.Any(), int64(404)).
		Times(1).
		Return(db.ScheduledEvent{}, pgx.ErrNoRows)

	d := newTestData(t, mockQ, mr)
	repo := NewEventRepo(d)

	e, err := repo.GetEvent(context.Background(), 404)
	require.NoError(t, err)
	assert.Nil(t, e)
}

func TestEventRepo_CreateEvent(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	d := newTestData(t, mockQ, mr)
	repo := NewEventRepo(d)

	startAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	endAt := startAt.Add(2 * time.Hour)
	coverImage := []biz.MediaInfo{{OssURL: "https://cdn.test/created.png"}}
	mediaAssets := []biz.MediaInfo{{OssURL: "oss://events/banner.png", BucketName: "bucket"}}
	mockEvent := testDBEvent(5)
	mockEvent.Name = "created"
	mockEvent.Status = 0
	mockEvent.StartAt = pgtype.Timestamptz{Time: startAt, Valid: true}
	mockEvent.EndAt = pgtype.Timestamptz{Time: endAt, Valid: true}
	mockEvent.CoverImage = []byte(`[{"OssURL":"https://cdn.test/created.png"}]`)
	mockEvent.MediaAssets = []byte(`[{"OssURL":"oss://events/banner.png","BucketName":"bucket"}]`)

	mockQ.EXPECT().
		CreateEvent(gomock.Any(), gomock.Any()).
		Times(1).
		DoAndReturn(func(ctx context.Context, arg db.CreateEventParams) (db.CreateEventRow, error) {
			assert.Equal(t, "created", arg.Name)
			assert.Equal(t, int16(0), arg.Status)
			assert.Equal(t, startAt, arg.StartAt.Time)
			assert.True(t, arg.StartAt.Valid)
			assert.Equal(t, endAt, arg.EndAt.Time)
			assert.True(t, arg.EndAt.Valid)
			assert.Equal(t, pgtype.Text{String: "created event", Valid: true}, arg.Description)

			var gotCoverImage []biz.MediaInfo
			require.NoError(t, json.Unmarshal(arg.CoverImage, &gotCoverImage))
			assert.Equal(t, coverImage, gotCoverImage)

			var gotMediaAssets []biz.MediaInfo
			require.NoError(t, json.Unmarshal(arg.MediaAssets, &gotMediaAssets))
			assert.Equal(t, mediaAssets, gotMediaAssets)
			return db.CreateEventRow(mockEvent), nil
		})

	mockQ.EXPECT().
		GetEvent(gomock.Any(), int64(5)).
		Times(1).
		Return(mockEvent, nil)

	e, err := repo.CreateEvent(context.Background(), "created", 0, coverImage, mediaAssets, "created event", startAt, endAt)
	require.NoError(t, err)
	assert.Equal(t, int64(5), e.ID)
	assert.Equal(t, "created", e.Name)

	cached, err := repo.GetEvent(context.Background(), 5)
	require.NoError(t, err)
	assert.Equal(t, int64(5), cached.ID)
	assert.Equal(t, "created", cached.Name)
}

func TestEventRepo_UpdateEvent(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	d := newTestData(t, mockQ, mr)
	repo := NewEventRepo(d)

	startAt := time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)
	endAt := startAt.Add(2 * time.Hour)
	coverImage := []biz.MediaInfo{{OssURL: "https://cdn.test/updated.png"}}
	mediaAssets := []biz.MediaInfo{{OssURL: "oss://events/updated.png", BucketName: "bucket"}}
	mockEvent := testDBEvent(6)
	mockEvent.Name = "updated"
	mockEvent.StartAt = pgtype.Timestamptz{Time: startAt, Valid: true}
	mockEvent.EndAt = pgtype.Timestamptz{Time: endAt, Valid: true}
	mockEvent.CoverImage = []byte(`[{"OssURL":"https://cdn.test/updated.png"}]`)
	mockEvent.MediaAssets = []byte(`[{"OssURL":"oss://events/updated.png","BucketName":"bucket"}]`)

	mockQ.EXPECT().
		UpdateEvent(gomock.Any(), gomock.Any()).
		Times(1).
		DoAndReturn(func(ctx context.Context, arg db.UpdateEventParams) (db.UpdateEventRow, error) {
			assert.Equal(t, int64(6), arg.ID)
			assert.Equal(t, "updated", arg.Name)
			assert.Equal(t, startAt, arg.StartAt.Time)
			assert.Equal(t, endAt, arg.EndAt.Time)
			var gotCoverImage []biz.MediaInfo
			require.NoError(t, json.Unmarshal(arg.CoverImage, &gotCoverImage))
			assert.Equal(t, coverImage, gotCoverImage)
			var gotMediaAssets []biz.MediaInfo
			require.NoError(t, json.Unmarshal(arg.MediaAssets, &gotMediaAssets))
			assert.Equal(t, mediaAssets, gotMediaAssets)
			return db.UpdateEventRow(mockEvent), nil
		})

	mockQ.EXPECT().
		GetEvent(gomock.Any(), int64(6)).
		Times(1).
		Return(mockEvent, nil)

	e, err := repo.UpdateEvent(context.Background(), 6, "updated", coverImage, mediaAssets, "updated event", startAt, endAt)
	require.NoError(t, err)
	assert.Equal(t, "updated", e.Name)

	cached, err := repo.GetEvent(context.Background(), 6)
	require.NoError(t, err)
	assert.Equal(t, "updated", cached.Name)
}

func TestEventRepo_UpdateEvent_NotFound(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockQ := mockdb.NewMockQuerier(ctrl)
	mr := miniredis.RunT(t)

	mockQ.EXPECT().
		UpdateEvent(gomock.Any(), gomock.Any()).
		Times(1).
		Return(db.UpdateEventRow{}, pgx.ErrNoRows)

	d := newTestData(t, mockQ, mr)
	repo := NewEventRepo(d)

	e, err := repo.UpdateEvent(context.Background(), 404, "missing", nil, nil, "", time.Time{}, time.Time{})
	require.NoError(t, err)
	assert.Nil(t, e)
}
