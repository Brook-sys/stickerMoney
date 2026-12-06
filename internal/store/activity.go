package store

import (
	"context"
	"strings"
	"time"
)

const maxActivityDays = 30

type ActivityDay struct {
	Start                                     time.Time
	Purchases, FreeDeliveries, PaidDeliveries int64
}

// DailyActivity returns only counts, in the same half-open window as Stats.
// Calendar boundaries use from's location, not fixed 24-hour intervals.
func (s *Store) DailyActivity(ctx context.Context, from, to time.Time) ([]ActivityDay, error) {
	if to.Before(from) {
		return nil, ErrInvalid
	}
	loc := from.Location()
	day := time.Date(from.Year(), from.Month(), from.Day(), 12, 0, 0, 0, loc)
	var slots []string
	var args []any
	for start := from; start.Before(to); {
		if len(slots) == maxActivityDays {
			return nil, ErrInvalid
		}
		day = day.AddDate(0, 0, 1)
		end := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
		if end.Day() != day.Day() {
			end = end.Add(time.Hour)
		}
		if !end.After(start) {
			return nil, ErrInvalid
		}
		if end.After(to) {
			end = to
		}
		slots = append(slots, "(?,?)")
		args = append(args, start.UnixMilli(), end.UnixMilli())
		start = end
	}
	if len(slots) == 0 {
		return nil, nil
	}

	// Both joins use existing time indexes. The query returns at most one
	// aggregate per local day and does not materialize per-person data in Go.
	rows, err := s.db.QueryContext(ctx, `WITH days(start_ms,end_ms) AS (VALUES `+strings.Join(slots, ",")+`)
	 SELECT d.start_ms,
	  (SELECT COUNT(*) FROM orders WHERE paid_at>0 AND paid_at>=d.start_ms AND paid_at<d.end_ms),
	  (SELECT COUNT(*) FROM jobs WHERE updated_at>=d.start_ms AND updated_at<d.end_ms AND state='delivered' AND credit='free'),
	  (SELECT COUNT(*) FROM jobs WHERE updated_at>=d.start_ms AND updated_at<d.end_ms AND state='delivered' AND credit='paid' AND NOT EXISTS(SELECT 1 FROM manual_job_credits WHERE job_id=jobs.id))
	 FROM days d ORDER BY d.start_ms`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ActivityDay, 0, len(slots))
	for rows.Next() {
		var a ActivityDay
		var start int64
		if err := rows.Scan(&start, &a.Purchases, &a.FreeDeliveries, &a.PaidDeliveries); err != nil {
			return nil, err
		}
		a.Start = time.UnixMilli(start).In(loc)
		result = append(result, a)
	}
	return result, rows.Err()
}
