package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/domain/model/options"
	dberr "github.com/webitel/media-exporter/internal/errors"
	"github.com/webitel/media-exporter/internal/store"
)

const exportJobActiveIndex = "export_job_active_uindex"

type Export struct {
	storage *Store
}

func NewExportStore(s *Store) (store.ExportStore, error) {
	if s == nil {
		return nil, dberr.NewDBInternalError("new_export_store", errors.New("store is nil"))
	}

	return &Export{storage: s}, nil
}

func exportJobColumns(prefix string) string {
	columns := []string{
		"id", "dc", "created_by", "type", "format", "separator", "params", "status", "next_page", "processed",
		"cancel_requested", "coalesce(%serror_id, '') as error_id", "coalesce(%serror_message, '') as error_message",
		"created_at", "updated_at", "paused_at", "completed_at",
	}

	for i, c := range columns {
		if strings.Contains(c, "%s") {
			columns[i] = fmt.Sprintf(c, prefix)
		} else {
			columns[i] = prefix + c
		}
	}

	return strings.Join(columns, ", ")
}

func scanExportJob(row pgx.Row, extra ...any) (*export.Job, error) {
	var (
		job                     export.Job
		typ, format, status     string
		errorID, errorMessage   string
		params                  []byte
		cancelRequested         bool
		nextPage                int32
		createdAt, updatedAt    time.Time
		pausedAt, completedAt   *time.Time
		id, domainID, createdBy int64
		processed               int64
	)

	dest := append([]any{
		&id, &domainID, &createdBy, &typ, &format, &job.Separator, &params, &status, &nextPage, &processed,
		&cancelRequested, &errorID, &errorMessage, &createdAt, &updatedAt, &pausedAt, &completedAt,
	}, extra...)

	if err := row.Scan(dest...); err != nil {
		return nil, err
	}

	job.ID = id
	job.DomainID = domainID
	job.CreatedBy = createdBy
	job.Type = export.Type(typ)
	job.Format = export.Format(format)
	job.Params = params
	job.Status = export.Status(status)
	job.NextPage = nextPage
	job.Processed = processed
	job.CancelRequested = cancelRequested
	job.ErrorID = errorID
	job.ErrorMessage = errorMessage
	job.CreatedAt = createdAt
	job.UpdatedAt = updatedAt
	job.PausedAt = pausedAt
	job.CompletedAt = completedAt

	return &job, nil
}

func (e *Export) Create(opts *options.CreateOptions, job *export.NewJob) (*export.Job, error) {
	db, err := e.storage.Database()
	if err != nil {
		return nil, dberr.NewDBInternalError("create_export_job", err)
	}

	query := `insert into media_exporter.export_job (dc, created_by, type, format, separator, params, token, status)
values ($1, $2, $3, $4, $5, $6::jsonb, $7, 'in_progress')
returning ` + exportJobColumns("")

	created, err := scanExportJob(db.QueryRow(opts, query,
		opts.Auth.GetDomainId(), opts.Auth.GetUserId(), string(job.Type), string(job.Format), job.Separator,
		string(job.Params), job.Token,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == exportJobActiveIndex {
			return nil, store.ErrExportAlreadyActive
		}

		return nil, dberr.NewDBInternalError("create_export_job", err)
	}

	return created, nil
}

func (e *Export) Get(opts *options.SearchOptions, id int64) (*export.Job, error) {
	db, err := e.storage.Database()
	if err != nil {
		return nil, dberr.NewDBInternalError("get_export_job", err)
	}

	query := `select ` + exportJobColumns("") + `
from media_exporter.export_job
where id = $1 and dc = $2 and created_by = $3`

	job, err := scanExportJob(db.QueryRow(opts, query, id, opts.Auth.GetDomainId(), opts.Auth.GetUserId()))
	if err != nil {
		return nil, exportQueryError("get_export_job", err)
	}

	return job, nil
}

func exportQueryError(op string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrExportNotFound
	}

	return dberr.NewDBInternalError(op, err)
}

func (e *Export) ListActive(opts *options.SearchOptions, typ export.Type) ([]*export.Job, error) {
	db, err := e.storage.Database()
	if err != nil {
		return nil, dberr.NewDBInternalError("list_active_export_jobs", err)
	}

	query := `select ` + exportJobColumns("") + `
from media_exporter.export_job
where dc = $1 and created_by = $2 and status in ('in_progress', 'paused') and ($3 = '' or type = $3)
order by created_at desc`

	rows, err := db.Query(opts, query, opts.Auth.GetDomainId(), opts.Auth.GetUserId(), string(typ))
	if err != nil {
		return nil, dberr.NewDBInternalError("list_active_export_jobs", err)
	}
	defer rows.Close()

	var jobs []*export.Job

	for rows.Next() {
		job, err := scanExportJob(rows)
		if err != nil {
			return nil, dberr.NewDBInternalError("list_active_export_jobs", err)
		}

		jobs = append(jobs, job)
	}

	if err := rows.Err(); err != nil {
		return nil, dberr.NewDBInternalError("list_active_export_jobs", err)
	}

	return jobs, nil
}

func (e *Export) Pause(opts *options.UpdateOptions, id int64) (*export.Job, error) {
	return e.updateOwned(opts, "pause_export_job", `update media_exporter.export_job
set status = 'paused', paused_at = now(), updated_at = now(), locked_until = null
where id = $1 and dc = $2 and created_by = $3 and status = 'in_progress' and not cancel_requested
returning `+exportJobColumns(""), id)
}

func (e *Export) Resume(opts *options.UpdateOptions, id int64, token string) (*export.Job, error) {
	return e.updateOwned(opts, "resume_export_job", `update media_exporter.export_job
set status = 'in_progress', paused_at = null, token = $4, updated_at = now()
where id = $1 and dc = $2 and created_by = $3 and status = 'paused'
  and paused_at >= now() - make_interval(secs => $5)
returning `+exportJobColumns(""), id, token, export.PausedTTL.Seconds())
}

func (e *Export) Cancel(opts *options.UpdateOptions, id int64) (*export.Job, error) {
	return e.updateOwned(opts, "cancel_export_job", `with u as (
    update media_exporter.export_job
    set status = case when status = 'paused' then 'canceled' else status end,
        cancel_requested = status = 'in_progress',
        token = case when status = 'paused' then null else token end,
        paused_at = case when status = 'paused' then null else paused_at end,
        updated_at = now()
    where id = $1 and dc = $2 and created_by = $3 and status in ('in_progress', 'paused')
    returning `+exportJobColumns("")+`
), d as (
    delete from media_exporter.export_job_part p
    using u
    where p.job_id = u.id and u.status = 'canceled'
)
select * from u`, id)
}

func (e *Export) updateOwned(opts *options.UpdateOptions, op, query string, id int64, args ...any) (*export.Job, error) {
	db, err := e.storage.Database()
	if err != nil {
		return nil, dberr.NewDBInternalError(op, err)
	}

	job, err := scanExportJob(db.QueryRow(opts, query,
		append([]any{id, opts.Auth.GetDomainId(), opts.Auth.GetUserId()}, args...)...,
	))
	if err != nil {
		return nil, exportQueryError(op, err)
	}

	return job, nil
}

func (e *Export) ReadParts(opts *options.SearchOptions, id int64, fn func(data []byte) error) (int, error) {
	db, err := e.storage.Database()
	if err != nil {
		return 0, dberr.NewDBInternalError("read_export_parts", err)
	}

	rows, err := db.Query(opts, `select p.data
from media_exporter.export_job_part p
         join media_exporter.export_job j on j.id = p.job_id
where j.id = $1 and j.dc = $2 and j.created_by = $3
order by p.n`, id, opts.Auth.GetDomainId(), opts.Auth.GetUserId())
	if err != nil {
		return 0, dberr.NewDBInternalError("read_export_parts", err)
	}
	defer rows.Close()

	var n int

	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return n, dberr.NewDBInternalError("read_export_parts", err)
		}

		if err := fn(data); err != nil {
			return n, err
		}

		n++
	}

	if err := rows.Err(); err != nil {
		return n, dberr.NewDBInternalError("read_export_parts", err)
	}

	return n, nil
}

func (e *Export) Claim(ctx context.Context, lockFor time.Duration) (*export.ClaimedJob, error) {
	db, err := e.storage.Database()
	if err != nil {
		return nil, dberr.NewDBInternalError("claim_export_job", err)
	}

	query := `update media_exporter.export_job j
set locked_until = now() + make_interval(secs => $1)
from (select id
      from media_exporter.export_job
      where status = 'in_progress' and (locked_until is null or locked_until < now())
      order by id
      limit 1 for update skip locked) c
where j.id = c.id
returning ` + exportJobColumns("j.") + `, coalesce(j.token, '')`

	var token string

	job, err := scanExportJob(db.QueryRow(ctx, query, lockFor.Seconds()), &token)
	if err != nil {
		return nil, exportQueryError("claim_export_job", err)
	}

	return &export.ClaimedJob{Job: *job, Token: token}, nil
}

func (e *Export) SavePage(
	ctx context.Context,
	id int64,
	page int32,
	data []byte,
	count int64,
	lockFor time.Duration,
) (saved, cancelRequested bool, err error) {
	db, err := e.storage.Database()
	if err != nil {
		return false, false, dberr.NewDBInternalError("save_export_page", err)
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		return false, false, dberr.NewDBInternalError("save_export_page", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err = tx.Exec(ctx, `insert into media_exporter.export_job_part (job_id, n, data)
values ($1, $2, $3)
on conflict (job_id, n) do update set data = excluded.data`, id, page, data); err != nil {
		return false, false, dberr.NewDBInternalError("save_export_page", err)
	}

	err = tx.QueryRow(ctx, `update media_exporter.export_job
set next_page = next_page + 1, processed = processed + $3,
    locked_until = now() + make_interval(secs => $4), updated_at = now()
where id = $1 and status = 'in_progress' and next_page = $2
returning cancel_requested`, id, page, count, lockFor.Seconds()).Scan(&cancelRequested)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}

	if err != nil {
		return false, false, dberr.NewDBInternalError("save_export_page", err)
	}

	if err = tx.Commit(ctx); err != nil {
		return false, false, dberr.NewDBInternalError("save_export_page", err)
	}

	return true, cancelRequested, nil
}

func (e *Export) Complete(ctx context.Context, id int64) error {
	db, err := e.storage.Database()
	if err != nil {
		return dberr.NewDBInternalError("complete_export_job", err)
	}

	if _, err = db.Exec(ctx, `update media_exporter.export_job
set status = 'completed', completed_at = now(), updated_at = now(), token = null, locked_until = null
where id = $1 and status = 'in_progress'`, id); err != nil {
		return dberr.NewDBInternalError("complete_export_job", err)
	}

	return nil
}

func (e *Export) Stop(ctx context.Context, id int64, status export.Status, errID, errMessage string) error {
	return e.finish(ctx, "stop_export_job", "in_progress", id, status, errID, errMessage)
}

func (e *Export) CancelPaused(ctx context.Context, id int64, errID, errMessage string) error {
	return e.finish(ctx, "cancel_paused_export_job", "paused", id, export.StatusCanceled, errID, errMessage)
}

func (e *Export) finish(
	ctx context.Context,
	op, fromStatus string,
	id int64,
	status export.Status,
	errID, errMessage string,
) error {
	db, err := e.storage.Database()
	if err != nil {
		return dberr.NewDBInternalError(op, err)
	}

	if _, err = db.Exec(ctx, `with u as (
    update media_exporter.export_job
    set status = $3, error_id = nullif($4, ''), error_message = nullif($5, ''),
        token = null, locked_until = null, paused_at = null, updated_at = now()
    where id = $1 and status = $2
    returning id
)
delete from media_exporter.export_job_part p
using u
where p.job_id = u.id`, id, fromStatus, string(status), errID, errMessage); err != nil {
		return dberr.NewDBInternalError(op, err)
	}

	return nil
}

func (e *Export) ExpirePaused(ctx context.Context, pausedBefore time.Time) (int64, error) {
	db, err := e.storage.Database()
	if err != nil {
		return 0, dberr.NewDBInternalError("expire_paused_export_jobs", err)
	}

	var n int64

	if err = db.QueryRow(ctx, `with u as (
    update media_exporter.export_job
    set status = 'expired', token = null, updated_at = now()
    where status = 'paused' and paused_at < $1
    returning id
), d as (
    delete from media_exporter.export_job_part p
    using u
    where p.job_id = u.id
)
select count(*) from u`, pausedBefore).Scan(&n); err != nil {
		return 0, dberr.NewDBInternalError("expire_paused_export_jobs", err)
	}

	return n, nil
}

func (e *Export) ListPausedTokens(ctx context.Context, limit int) ([]export.PausedToken, error) {
	db, err := e.storage.Database()
	if err != nil {
		return nil, dberr.NewDBInternalError("list_paused_export_tokens", err)
	}

	rows, err := db.Query(ctx, `select id, token
from media_exporter.export_job
where status = 'paused' and token is not null
order by paused_at
limit $1`, limit)
	if err != nil {
		return nil, dberr.NewDBInternalError("list_paused_export_tokens", err)
	}
	defer rows.Close()

	var tokens []export.PausedToken

	for rows.Next() {
		var t export.PausedToken
		if err := rows.Scan(&t.JobID, &t.Token); err != nil {
			return nil, dberr.NewDBInternalError("list_paused_export_tokens", err)
		}

		tokens = append(tokens, t)
	}

	if err := rows.Err(); err != nil {
		return nil, dberr.NewDBInternalError("list_paused_export_tokens", err)
	}

	return tokens, nil
}

func (e *Export) PurgeCompleted(ctx context.Context, completedBefore time.Time) (int64, error) {
	db, err := e.storage.Database()
	if err != nil {
		return 0, dberr.NewDBInternalError("purge_completed_export_parts", err)
	}

	tag, err := db.Exec(ctx, `delete from media_exporter.export_job_part p
using media_exporter.export_job j
where p.job_id = j.id and j.status = 'completed' and j.completed_at < $1`, completedBefore)
	if err != nil {
		return 0, dberr.NewDBInternalError("purge_completed_export_parts", err)
	}

	return tag.RowsAffected(), nil
}
