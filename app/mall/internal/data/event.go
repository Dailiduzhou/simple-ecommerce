package data

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"time"

	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/biz"
	"github.com/Dailiduzhou/simple-ecommerce/app/mall/internal/data/db"
	"github.com/go-kratos/kratos/v2/errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

var _ biz.EventRepo = (*EventRepo)(nil)

type EventRepo struct {
	data *Data
}

func NewEventRepo(data *Data) *EventRepo {
	return &EventRepo{data: data}
}

func (r *EventRepo) CreateEvent(ctx context.Context, name string, status int16, coverImage []biz.MediaInfo, mediaAssets []biz.MediaInfo, description string, startAt time.Time, endAt time.Time) (*biz.Event, error) {
	if err := biz.ValidateEventStatus(int32(status)); err != nil {
		return nil, err
	}
	coverImageJSON, err := json.Marshal(coverImage)
	if err != nil {
		return nil, err
	}
	mediaAssetsJSON, err := json.Marshal(mediaAssets)
	if err != nil {
		return nil, err
	}

	e, err := r.data.DB(ctx).CreateEvent(ctx, db.CreateEventParams{
		Name:        name,
		Status:      status,
		StartAt:     toPgTimestamp(startAt),
		EndAt:       toPgTimestamp(endAt),
		CoverImage:  coverImageJSON,
		MediaAssets: mediaAssetsJSON,
		Description: pgtype.Text{String: description, Valid: description != ""},
	})
	if err != nil {
		return nil, err
	}

	bizEvent := toBizEvent(db.ScheduledEvent(e))
	return &bizEvent, nil
}

func (r *EventRepo) DeleteEvent(ctx context.Context, id int64) error {
	if err := r.data.DB(ctx).SoftDeleteEvent(ctx, id); err != nil {
		return err
	}
	return nil
}

// The database clock determines both membership and phase. A cached page can
// become invalid at a boundary even when none of its rows have changed.
func (r *EventRepo) GetEvent(ctx context.Context, id int64) (*biz.Event, error) {
	row, err := r.data.DB(ctx).GetEvent(ctx, id)
	if stderrors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	value := toBizEvent(row)
	return &value, nil
}

func (r *EventRepo) ListEvents(ctx context.Context, status *int32, limit int32, offset int32) ([]biz.Event, error) {
	if status != nil {
		if err := biz.ValidateEventStatus(*status); err != nil {
			return nil, err
		}
	}
	var rows []db.ScheduledEvent
	var err error
	q := r.data.DB(ctx)
	if status != nil {
		rows, err = q.ListEventsByStatus(ctx, db.ListEventsByStatusParams{Status: int16(*status), Limit: limit, Offset: offset})
	} else {
		rows, err = q.ListEvents(ctx, db.ListEventsParams{Limit: limit, Offset: offset})
	}
	if err != nil {
		return nil, err
	}
	return toBizEvents(rows), nil
}

func (r *EventRepo) UpdateEvent(ctx context.Context, id int64, name string, coverImage []biz.MediaInfo, mediaAssets []biz.MediaInfo, description string, startAt time.Time, endAt time.Time) (*biz.Event, error) {
	coverImageJSON, err := json.Marshal(coverImage)
	if err != nil {
		return nil, err
	}
	mediaAssetsJSON, err := json.Marshal(mediaAssets)
	if err != nil {
		return nil, err
	}

	e, err := r.data.DB(ctx).UpdateEvent(ctx, db.UpdateEventParams{
		ID:          id,
		Name:        name,
		StartAt:     toPgTimestamp(startAt),
		EndAt:       toPgTimestamp(endAt),
		CoverImage:  coverImageJSON,
		MediaAssets: mediaAssetsJSON,
		Description: pgtype.Text{String: description, Valid: description != ""},
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}

	bizEvent := toBizEvent(db.ScheduledEvent(e))
	return &bizEvent, nil
}

func (r *EventRepo) UpdateEventStatus(ctx context.Context, id int64, status int32) error {
	if err := biz.ValidateEventStatus(status); err != nil {
		return err
	}
	if _, err := r.data.DB(ctx).UpdateEventStatus(ctx, db.UpdateEventStatusParams{
		ID:     id,
		Status: int16(status),
	}); err != nil {
		if stderrors.Is(err, pgx.ErrNoRows) {
			event, err := r.GetEvent(ctx, id)
			if err != nil {
				return err
			}
			if event == nil {
				return errors.NotFound("EVENT_NOT_FOUND", "event not found")
			}
			return errors.Conflict("EVENT_STATUS_CONFLICT", "change the event window before moving to an earlier phase")
		}
		return err
	}
	return nil
}

func toPgTimestamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: !t.IsZero()}
}

func toBizEvent(e db.ScheduledEvent) biz.Event {
	return biz.Event{
		ID:          e.ID,
		Name:        e.Name,
		Status:      e.Status,
		CoverImage:  parseMediaInfoJSON(e.CoverImage),
		MediaAssets: parseMediaInfoJSON(e.MediaAssets),
		Description: e.Description.String,
		StartAt:     e.StartAt.Time,
		EndAt:       e.EndAt.Time,
		CreatedAt:   e.CreatedAt.Time,
		UpdatedAt:   e.UpdatedAt.Time,
		DeletedAt:   timePtr(e.DeletedAt),
	}
}

func toBizEvents(es []db.ScheduledEvent) []biz.Event {
	result := make([]biz.Event, len(es))
	for i, e := range es {
		result[i] = toBizEvent(e)
	}
	return result
}
