package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type JobState string

const (
	JobQueued     JobState = "queued"
	JobProcessing JobState = "processing"
	JobSending    JobState = "sending"
	JobDelivered  JobState = "delivered"
	JobFailed     JobState = "failed"
	JobUncertain  JobState = "uncertain"
	JobRejected   JobState = "rejected"
	JobExpired    JobState = "expired"
)

type CreditKind string

const (
	CreditFree     CreditKind = "free"
	CreditPaid     CreditKind = "paid"
	RejectCapacity            = "queue_full"
	RejectNoCredit            = "no_credit"
)

const framingSchema = `ALTER TABLE jobs ADD COLUMN fill_square INTEGER NOT NULL DEFAULT 0 CHECK(fill_square IN (0,1));`

// Admission takes an opaque, replayable input reference, never the media itself.
// RejectReason can record a preliminary validation failure without a reservation.
// A zero MaxJobs or MaxBytes means that particular limit is not configured.
type Admission struct {
	Bot, Chat, MessageID, InputRef, RejectReason string
	ReservedBytes, MaxBytes                      int64
	MaxJobs                                      int
	FillSquare                                   bool
}

type Job struct {
	ID                                                int64
	Bot, Chat, MessageID, InputRef, OutputRef, Reason string
	State                                             JobState
	Credit                                            CreditKind
	Attempt                                           int
	ReservedBytes                                     int64
	FillSquare                                        bool
	CreatedAt, ClaimedAt, UpdatedAt, UncertainAt      time.Time
}

const jobColumns = `j.id,u.bot,u.chat,j.message_id,j.input_ref,j.output_ref,j.reason,j.state,
 COALESCE(j.credit,''),j.attempt,j.reserved_bytes,j.created_at,j.claimed_at,j.updated_at,j.uncertain_at,j.fill_square`
const jobsFrom = ` FROM jobs j JOIN users u ON u.id=j.user_id `

func scanJob(row scanner) (j Job, err error) {
	var created, claimed, updated, uncertain int64
	err = notFound(row.Scan(&j.ID, &j.Bot, &j.Chat, &j.MessageID, &j.InputRef, &j.OutputRef, &j.Reason,
		&j.State, &j.Credit, &j.Attempt, &j.ReservedBytes, &created, &claimed, &updated, &uncertain, &j.FillSquare))
	j.CreatedAt, j.ClaimedAt, j.UpdatedAt, j.UncertainAt = decodeTime(created), decodeTime(claimed), decodeTime(updated), decodeTime(uncertain)
	return
}

func validateKey(bot, chat, message string) bool { return bot != "" && chat != "" && message != "" }

// Admit is atomic with inbound deduplication, queue capacity and credit reservation.
// A duplicate returns the original record, including an original rejection.
func (s *Store) Admit(ctx context.Context, a Admission) (j Job, duplicate bool, err error) {
	if !validateKey(a.Bot, a.Chat, a.MessageID) || a.ReservedBytes < 0 || a.MaxBytes < 0 || a.MaxJobs < 0 {
		return Job{}, false, ErrInvalid
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		uid, err := ensureUser(ctx, tx, a.Bot, a.Chat)
		if err != nil {
			return err
		}
		j, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.user_id=? AND j.message_id=?`, uid, a.MessageID))
		if err == nil {
			duplicate = true
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		at := nowMillis()
		if _, err := recordInbound(ctx, tx, uid, a.MessageID, at); err != nil {
			return err
		}
		j = Job{Bot: a.Bot, Chat: a.Chat, MessageID: a.MessageID, State: JobQueued, CreatedAt: decodeTime(at), UpdatedAt: decodeTime(at), Reason: a.RejectReason}
		if j.Reason == "" && (a.MaxJobs > 0 || a.MaxBytes > 0) {
			var active int
			var used int64
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(reserved_bytes),0) FROM jobs WHERE state IN ('queued','processing','sending')`).Scan(&active, &used); err != nil {
				return err
			}
			if (a.MaxJobs > 0 && active >= a.MaxJobs) || (a.MaxBytes > 0 && (used > a.MaxBytes || a.ReservedBytes > a.MaxBytes-used)) {
				j.Reason = RejectCapacity
			}
		}
		var manual bool
		if j.Reason == "" {
			b, _, err := catalogBalances(ctx, tx, uid)
			if err != nil {
				return err
			}
			switch {
			case b.Free > 0:
				j.Credit = CreditFree
			case b.Manual > 0:
				j.Credit, manual = CreditPaid, true
			case b.Purchased > 0:
				j.Credit = CreditPaid
			default:
				j.Reason = RejectNoCredit
			}
		}
		var credit any
		if j.Reason != "" {
			j.State = JobRejected
		} else {
			credit = j.Credit
			j.InputRef = a.InputRef
			j.ReservedBytes = a.ReservedBytes
			j.FillSquare = a.FillSquare
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO jobs(user_id,message_id,input_ref,reason,state,credit,reserved_bytes,created_at,updated_at,fill_square)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`, uid, j.MessageID, j.InputRef, j.Reason, j.State, credit, j.ReservedBytes, at, at, j.FillSquare)
		if err != nil {
			return err
		}
		j.ID, err = r.LastInsertId()
		if err != nil {
			return err
		}
		if j.State == JobQueued {
			if _, err := tx.ExecContext(ctx, `INSERT INTO credit_events(operation,user_id,credit,kind,delta,at,job_id)
			 VALUES(?,?,?,'reserve',-1,?,?)`, fmt.Sprintf("reserve:%d", j.ID), uid, j.Credit, at, j.ID); err != nil {
				return err
			}
			if manual {
				_, err := tx.ExecContext(ctx, `INSERT INTO manual_job_credits(job_id) VALUES(?)`, j.ID)
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Job{}, false, err
	}
	return
}

func (s *Store) GetJob(ctx context.Context, id int64) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.id=?`, id))
}

// JobForMessage finds one recorded job by the durable user/message key.
// ErrNotFound means the message was accepted but never admitted as a job.
func (s *Store) JobForMessage(ctx context.Context, bot, chat, messageID string) (Job, error) {
	if !validateKey(bot, chat, messageID) {
		return Job{}, ErrInvalid
	}
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE u.bot=? AND u.chat=? AND j.message_id=?`, bot, chat, messageID))
}

// ActiveJob returns the user's current in-flight job or first queued job.
func (s *Store) ActiveJob(ctx context.Context, bot, chat string) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE u.bot=? AND u.chat=?
	 AND j.state IN ('processing','sending','queued') ORDER BY j.state='queued',j.id LIMIT 1`, bot, chat))
}

// RecentJob returns the most recently admitted job, including rejections.
func (s *Store) RecentJob(ctx context.Context, bot, chat string) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE u.bot=? AND u.chat=? ORDER BY j.id DESC LIMIT 1`, bot, chat))
}

// CancelQueued releases a reservation for a job not yet claimed. Callers must
// verify ownership before cancellation; the ID is an internal identifier.
func (s *Store) CancelQueued(ctx context.Context, id int64, reason string) error {
	if reason == "" {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.id=?`, id))
		if err != nil {
			return err
		}
		if j.State == JobFailed && j.Attempt == 0 && j.Reason == reason {
			return nil
		}
		if j.State != JobQueued {
			return ErrConflict
		}
		return setJobState(ctx, tx, j, JobFailed, "", reason, nowMillis())
	})
}

// CancelQueuedForUser atomically releases the oldest waiting job owned by this
// user, ignoring any in-flight job. ErrNotFound means nothing was queued.
func (s *Store) CancelQueuedForUser(ctx context.Context, bot, chat, reason string) (j Job, err error) {
	if bot == "" || chat == "" || reason == "" {
		return Job{}, ErrInvalid
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		j, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE u.bot=? AND u.chat=? AND j.state='queued' ORDER BY j.id LIMIT 1`, bot, chat))
		if err != nil {
			return err
		}
		at := nowMillis()
		if err := setJobState(ctx, tx, j, JobFailed, "", reason, at); err != nil {
			return err
		}
		j.State, j.Reason, j.UpdatedAt, j.InputRef = JobFailed, reason, decodeTime(at), ""
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return
}

// DelayedJobs returns candidates, not authorization to send. Claim each
// candidate with ClaimDelayNotice before sending any notice.
func (s *Store) DelayedJobs(ctx context.Context, before time.Time, limit int) ([]Job, error) {
	if limit < 1 || limit > 1000 {
		return nil, ErrInvalid
	}
	jobs, err := jobList(ctx, s.db, `WHERE j.delay_notice_at=0 AND j.state IN ('queued','processing') AND j.created_at<=?
	 ORDER BY j.created_at,j.id LIMIT ?`, before.UnixMilli(), limit)
	for i := range jobs {
		jobs[i].InputRef = ""
	}
	return jobs, err
}

// ClaimDelayNotice atomically marks an eligible notice as attempted. A crash
// after claiming may lose the notice; the caller must never replay it. 'before'
// is a cutoff on admission time. A sending or terminal job is ineligible.
func (s *Store) ClaimDelayNotice(ctx context.Context, id int64, before time.Time) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE jobs SET delay_notice_at=? WHERE id=? AND state IN ('queued','processing')
	 AND delay_notice_at=0 AND created_at<=?`, nowMillis(), id, before.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// Claim returns the oldest queued job of the least recently served eligible user.
// The attempt number is the worker fencing token for every subsequent mutation.
func (s *Store) Claim(ctx context.Context) (j Job, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		j, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.state='queued'
		 AND NOT EXISTS(SELECT 1 FROM jobs a WHERE a.user_id=j.user_id AND a.state IN ('processing','sending'))
		 ORDER BY u.last_claim,j.id LIMIT 1`))
		if err != nil {
			return err
		}
		at := nowMillis()
		if _, err = tx.ExecContext(ctx, `UPDATE settings SET value=value+1 WHERE name='claim_sequence'`); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE users SET last_claim=(SELECT value FROM settings WHERE name='claim_sequence')
		 WHERE id=(SELECT user_id FROM jobs WHERE id=?)`, j.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET state='processing',attempt=attempt+1,claimed_at=?,updated_at=?,reason='' WHERE id=?`, at, at, j.ID); err != nil {
			return err
		}
		j.State, j.Attempt, j.ClaimedAt, j.UpdatedAt, j.Reason = JobProcessing, j.Attempt+1, decodeTime(at), decodeTime(at), ""
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return
}

// BeginSend commits the sending intent before any outbound send is attempted.
// An already-sending job returns ErrConflict even with the same ref: never use a
// replayed BeginSend to authorize a second send. Use an empty ref only when the
// transport cannot allocate a reference ahead of time.
func (s *Store) BeginSend(ctx context.Context, id int64, attempt int, ref string) error {
	if id <= 0 || attempt <= 0 {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE jobs SET state='sending',output_ref=?,updated_at=?
		 WHERE id=? AND attempt=? AND state='processing'`, ref, nowMillis(), id, attempt)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrConflict
		}
		return nil
	})
}

func (s *Store) Deliver(ctx context.Context, id int64, attempt int, ref string) error {
	if attempt <= 0 {
		return ErrInvalid
	}
	return s.workerTransition(ctx, id, attempt, JobDelivered, ref, "")
}

// Fail is for proven failures, including only sends known not to have delivered.
func (s *Store) Fail(ctx context.Context, id int64, attempt int, reason string) error {
	if attempt <= 0 || reason == "" {
		return ErrInvalid
	}
	return s.workerTransition(ctx, id, attempt, JobFailed, "", reason)
}

func (s *Store) MarkUncertain(ctx context.Context, id int64, attempt int, reason string) error {
	if attempt <= 0 || reason == "" {
		return ErrInvalid
	}
	return s.workerTransition(ctx, id, attempt, JobUncertain, "", reason)
}

func (s *Store) workerTransition(ctx context.Context, id int64, attempt int, target JobState, ref, reason string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.id=?`, id))
		if err != nil {
			return err
		}
		if j.Attempt != attempt {
			return ErrConflict
		}
		if j.State == target {
			if ref != "" && j.OutputRef != ref {
				return ErrConflict
			}
			return nil
		}
		if j.State != JobSending && !(j.State == JobProcessing && target == JobFailed) {
			return ErrConflict
		}
		return setJobState(ctx, tx, j, target, ref, reason, nowMillis())
	})
}

func setJobState(ctx context.Context, tx *sql.Tx, j Job, target JobState, ref, reason string, at int64) error {
	var uncertain int64
	if target == JobUncertain {
		uncertain = at
	} else if !j.UncertainAt.IsZero() {
		uncertain = j.UncertainAt.UnixMilli()
	}
	if ref == "" {
		ref = j.OutputRef
	}
	input := j.InputRef
	if target != JobQueued {
		input = ""
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state=?,input_ref=?,output_ref=?,reason=?,updated_at=?,uncertain_at=? WHERE id=?`, target, input, ref, reason, at, uncertain, j.ID); err != nil {
		return err
	}
	var kind string
	var delta int
	switch target {
	case JobDelivered:
		kind = "consume"
	case JobFailed, JobExpired:
		kind, delta = "release", 1
	default:
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO credit_events(operation,user_id,credit,kind,delta,at,job_id)
	 SELECT ?,user_id,credit,?,?,?,id FROM jobs WHERE id=?`, fmt.Sprintf("settle:%d", j.ID), kind, delta, at, j.ID)
	return err
}

// UncertainJobs returns recent unresolved sends without fetching media.
func (s *Store) UncertainJobs(ctx context.Context, limit int) ([]Job, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.state='uncertain' ORDER BY j.uncertain_at,j.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// ResolveUncertain settles an uncertain send without retrying it. Passing false
// is an explicit release decision, not evidence that transport did not deliver.
func (s *Store) ResolveUncertain(ctx context.Context, id int64, delivered bool, reason string) error {
	if reason == "" {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		j, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+jobsFrom+`WHERE j.id=?`, id))
		if err != nil {
			return err
		}
		target := JobFailed
		if delivered {
			target = JobDelivered
		}
		if j.State == target && !j.UncertainAt.IsZero() {
			return nil
		}
		if j.State != JobUncertain {
			return ErrConflict
		}
		return setJobState(ctx, tx, j, target, "", reason, nowMillis())
	})
}

type Recovery struct{ Requeued, Uncertain, Failed int }

// Recover is boot-only, after previous workers are stopped and before new ones
// start. Processing jobs can retry up to maxAttempts; sending jobs never retry.
func (s *Store) Recover(ctx context.Context, maxAttempts int) (r Recovery, err error) {
	if maxAttempts < 1 {
		return Recovery{}, ErrInvalid
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		jobs, err := jobList(ctx, tx, `WHERE j.state IN ('processing','sending') ORDER BY j.id`)
		if err != nil {
			return err
		}
		at := nowMillis()
		for _, j := range jobs {
			var state JobState
			var reason string
			switch {
			case j.State == JobSending:
				state, reason = JobUncertain, "interrupted_send"
				r.Uncertain++
			case j.Attempt >= maxAttempts:
				state, reason = JobFailed, "attempt_limit"
				r.Failed++
			default:
				state, reason = JobQueued, "interrupted_processing"
				r.Requeued++
			}
			if err := setJobState(ctx, tx, j, state, "", reason, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Recovery{}, err
	}
	return
}

func (s *Store) ExpireQueued(ctx context.Context, before time.Time) (jobs []Job, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		var err error
		jobs, err = jobList(ctx, tx, `WHERE j.state='queued' AND j.created_at<? ORDER BY j.id`, before.UnixMilli())
		if err != nil {
			return err
		}
		at := nowMillis()
		for i, j := range jobs {
			if err := setJobState(ctx, tx, j, JobExpired, "", "queue_timeout", at); err != nil {
				return err
			}
			jobs[i].State, jobs[i].Reason, jobs[i].UpdatedAt, jobs[i].InputRef = JobExpired, "queue_timeout", decodeTime(at), ""
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return
}

type jobQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func jobList(ctx context.Context, tx jobQuerier, clause string, args ...any) ([]Job, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+jobsFrom+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
