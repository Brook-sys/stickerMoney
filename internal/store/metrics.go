package store

import (
	"context"
	"database/sql"
	"time"
)

// StageMetric contains no media, locator or user identifier. Nil CPU or peak
// memory means unavailable; a measured zero must be supplied explicitly.
type StageMetric struct {
	JobID                   int64
	Attempt                 int
	Stage, Profile, Outcome string
	Credit                  CreditKind // Populated by StageMetrics from the job.
	Wall, OutputDuration    time.Duration
	CPU                     *time.Duration
	PeakBytes               *int64
	InputBytes, OutputBytes int64
	At                      time.Time
}

// RecordStage accepts one observation per job attempt and stage. Repeating a
// write retains the first observation. Interrupted attempts can lack stages.
func (s *Store) RecordStage(ctx context.Context, m StageMetric) error {
	if m.JobID <= 0 || m.Attempt <= 0 || m.Stage == "" || m.Outcome == "" || m.Wall < 0 || m.OutputDuration < 0 ||
		m.InputBytes < 0 || m.OutputBytes < 0 || (m.CPU != nil && *m.CPU < 0) || (m.PeakBytes != nil && *m.PeakBytes < 0) {
		return ErrInvalid
	}
	at := m.At.UnixMilli()
	if m.At.IsZero() {
		at = nowMillis()
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		var attempts int
		if err := tx.QueryRowContext(ctx, `SELECT attempt FROM jobs WHERE id=?`, m.JobID).Scan(&attempts); err != nil {
			return notFound(err)
		}
		if m.Attempt > attempts {
			return ErrConflict
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO stage_metrics VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(job_id,attempt,stage) DO NOTHING`, m.JobID, m.Attempt, m.Stage, m.Profile, m.Outcome, int64(m.Wall), m.CPU, m.PeakBytes, m.InputBytes, m.OutputBytes, int64(m.OutputDuration), at)
		return err
	})
}

// StageMetrics returns a bounded chronological raw sample of aggregate-safe
// measurements in [from,to); callers should use a timeout for admin queries.
func (s *Store) StageMetrics(ctx context.Context, from, to time.Time, limit int) ([]StageMetric, error) {
	if to.Before(from) || limit < 1 || limit > 10000 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.job_id,m.attempt,m.stage,m.profile,m.outcome,m.wall_ns,m.cpu_ns,m.peak_bytes,m.input_bytes,m.output_bytes,m.output_ns,m.at,CASE WHEN c.job_id IS NOT NULL THEN 'manual' ELSE COALESCE(j.credit,'') END
	 FROM stage_metrics m JOIN jobs j ON j.id=m.job_id LEFT JOIN manual_job_credits c ON c.job_id=j.id WHERE m.at>=? AND m.at<? ORDER BY m.at,m.job_id,m.attempt,m.stage LIMIT ?`, from.UnixMilli(), to.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StageMetric
	for rows.Next() {
		var m StageMetric
		var cpu, peak sql.NullInt64
		var at int64
		if err := rows.Scan(&m.JobID, &m.Attempt, &m.Stage, &m.Profile, &m.Outcome, &m.Wall, &cpu, &peak, &m.InputBytes, &m.OutputBytes, &m.OutputDuration, &at, &m.Credit); err != nil {
			return nil, err
		}
		if cpu.Valid {
			d := time.Duration(cpu.Int64)
			m.CPU = &d
		}
		if peak.Valid {
			m.PeakBytes = &peak.Int64
		}
		m.At = decodeTime(at)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) PruneStageMetrics(ctx context.Context, before time.Time, limit int) (int64, error) {
	if limit < 1 || limit > 10000 {
		return 0, ErrInvalid
	}
	r, err := s.db.ExecContext(ctx, `DELETE FROM stage_metrics WHERE rowid IN (SELECT rowid FROM stage_metrics WHERE at<? ORDER BY at LIMIT ?)`, before.UnixMilli(), limit)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// Stats uses [from,to) for period counts. Queued, Processing, Sending,
// OpenReservations, PaidWithoutGrant and OldestQueuedAt are live gauges, not
// historical samples. Uncertain counts jobs first marked uncertain in period,
// whether or not they were later resolved.
type Stats struct {
	People, NewPeople, ReturningPeople                                      int64
	Buyers, Purchases, GrossCents, Refunds, RefundedCents, PaidWithoutGrant int64
	FreeDeliveries, PaidDeliveries, Failed, Rejected, Expired, Uncertain    int64
	Queued, Processing, Sending, OpenReservations                           int64
	OldestQueuedAt                                                          time.Time
}

func (s *Store) Stats(ctx context.Context, from, to time.Time) (st Stats, err error) {
	if to.Before(from) {
		return Stats{}, ErrInvalid
	}
	var oldest int64
	err = s.db.QueryRowContext(ctx, `WITH range(from_ms,to_ms) AS (VALUES(?,?)),
	 speakers AS (SELECT DISTINCT i.user_id FROM inbound i, range r WHERE i.at>=r.from_ms AND i.at<r.to_ms),
	 audience AS (SELECT COUNT(*) people,COUNT(*) FILTER(WHERE NOT EXISTS (SELECT 1 FROM inbound i,range r
	  WHERE i.user_id=s.user_id AND i.at<r.from_ms)) new_people FROM speakers s),
	 sales AS (SELECT COUNT(DISTINCT user_id) buyers,COUNT(*) purchases,COALESCE(SUM(price_cents),0) gross
	  FROM orders,range r WHERE paid_at>0 AND paid_at>=r.from_ms AND paid_at<r.to_ms),
	 refunds AS (SELECT COUNT(*) refunds,COALESCE(SUM(price_cents),0) refunded
	  FROM orders,range r WHERE refunded_at>0 AND refunded_at>=r.from_ms AND refunded_at<r.to_ms),
	 outcomes AS (SELECT COUNT(*) FILTER(WHERE state='delivered' AND credit='free') free_deliveries,
	  COUNT(*) FILTER(WHERE state='delivered' AND credit='paid' AND NOT EXISTS(SELECT 1 FROM manual_job_credits WHERE job_id=jobs.id)) paid_deliveries,
	  COUNT(*) FILTER(WHERE state='failed') failed, COUNT(*) FILTER(WHERE state='rejected') rejected,
	  COUNT(*) FILTER(WHERE state='expired') expired FROM jobs,range r WHERE updated_at>=r.from_ms AND updated_at<r.to_ms),
	 queue AS (SELECT COUNT(*) FILTER(WHERE state='queued') queued, COUNT(*) FILTER(WHERE state='processing') processing,
	  COUNT(*) FILTER(WHERE state='sending') sending,COUNT(*) reservations,
	  COALESCE(MIN(created_at) FILTER(WHERE state='queued'),0) oldest FROM jobs WHERE state IN ('queued','processing','sending','uncertain'))
	 SELECT people,new_people,people-new_people,buyers,purchases,gross,refunds,refunded,
	  (SELECT COUNT(*) FROM orders o WHERE o.paid_at>0 AND NOT EXISTS
	   (SELECT 1 FROM credit_events c WHERE c.order_id=o.id AND c.kind='grant')),
	  free_deliveries,paid_deliveries,failed,rejected,expired,
	  (SELECT COUNT(*) FROM jobs,range r WHERE uncertain_at>0 AND uncertain_at>=r.from_ms AND uncertain_at<r.to_ms),
	  queued,processing,sending,reservations,oldest FROM audience,sales,refunds,outcomes,queue`, from.UnixMilli(), to.UnixMilli()).Scan(
		&st.People, &st.NewPeople, &st.ReturningPeople, &st.Buyers, &st.Purchases, &st.GrossCents, &st.Refunds, &st.RefundedCents, &st.PaidWithoutGrant,
		&st.FreeDeliveries, &st.PaidDeliveries, &st.Failed, &st.Rejected, &st.Expired, &st.Uncertain, &st.Queued, &st.Processing, &st.Sending, &st.OpenReservations, &oldest)
	if err != nil {
		return Stats{}, err
	}
	st.OldestQueuedAt = decodeTime(oldest)
	return
}
