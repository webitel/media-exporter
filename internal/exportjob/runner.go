package exportjob

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	authclient "buf.build/gen/go/webitel/webitel-go/grpc/go/_gogrpc"
	authmodel "buf.build/gen/go/webitel/webitel-go/protocolbuffers/go"

	"github.com/webitel/media-exporter/api/cases"
	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/store"
)

const (
	exportJobLock          = time.Minute
	exportJobPollInterval  = 2 * time.Second
	exportSweepInterval    = time.Minute
	exportPausedTokenBatch = 100
	exportAccessHeader     = "x-webitel-access"
)

type Source interface {
	FetchPage(ctx context.Context, job *export.ClaimedJob, page int32) (*export.Page, error)
}

type CasesSource struct {
	client cases.CasesClient
}

func (s *CasesSource) FetchPage(ctx context.Context, job *export.ClaimedJob, page int32) (*export.Page, error) {
	req := &cases.ExportCasesRequest{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(job.Params, req); err != nil {
		return nil, status.Error(codes.InvalidArgument, "export params do not match the cases export request")
	}

	req.Format = string(export.FormatCSV)
	req.Separator = ""
	req.Page = page
	req.Size = export.PageSize

	stream, err := s.client.ExportCases(withAccessToken(ctx, job.Token), req)
	if err != nil {
		return nil, err
	}

	result := &export.Page{}

	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return result, nil
		}

		if err != nil {
			return nil, err
		}

		result.Data = append(result.Data, msg.GetData()...)
		result.Count += msg.GetCount()
		result.Next = msg.GetNext()
	}
}

func withAccessToken(ctx context.Context, token string) context.Context {
	return metadata.NewOutgoingContext(ctx, metadata.Pairs(exportAccessHeader, token))
}

type Runner struct {
	store   store.ExportStore
	sources map[export.Type]Source
	auth    authclient.AuthClient
	log     *slog.Logger
}

func (r *Runner) runWorker(ctx context.Context) {
	for {
		job, err := r.store.Claim(ctx, exportJobLock)
		if err == nil {
			r.process(ctx, job)

			continue
		}

		if !errors.Is(err, store.ErrExportNotFound) && ctx.Err() == nil {
			r.log.ErrorContext(ctx, "claim export job failed", slog.Any("err", err))
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(exportJobPollInterval):
		}
	}
}

func (r *Runner) process(ctx context.Context, job *export.ClaimedJob) {
	log := r.log.With(slog.Int64("export_id", job.ID), slog.String("type", string(job.Type)))

	if job.CancelRequested {
		r.stop(ctx, log, job.ID, export.StatusCanceled, "", "")

		return
	}

	source, ok := r.sources[job.Type]
	if !ok {
		r.stop(ctx, log, job.ID, export.StatusFailed, export.ErrIDTypeInvalid, "export type is not supported")

		return
	}

	for page := job.NextPage; ; page++ {
		result, err := source.FetchPage(ctx, job, page)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			if status.Code(err) == codes.Unauthenticated {
				r.stop(ctx, log, job.ID, export.StatusCanceled, export.ErrIDSessionLost, "the user session has ended")

				return
			}

			log.WarnContext(ctx, "export page failed", slog.Any("page", page), slog.String("code", status.Code(err).String()))
			r.stop(ctx, log, job.ID, export.StatusFailed, export.ErrIDSourceFailed, status.Convert(err).Message())

			return
		}

		saved, cancelRequested, err := r.store.SavePage(ctx, job.ID, page, result.Data, result.Count, exportJobLock)
		if err != nil {
			log.ErrorContext(ctx, "save export page failed", slog.Any("page", page), slog.Any("err", err))

			return
		}

		if !saved {
			return
		}

		if !result.Next {
			if err := r.store.Complete(ctx, job.ID); err != nil {
				log.ErrorContext(ctx, "complete export job failed", slog.Any("err", err))
			}

			return
		}

		if cancelRequested {
			r.stop(ctx, log, job.ID, export.StatusCanceled, "", "")

			return
		}
	}
}

func (r *Runner) stop(ctx context.Context, log *slog.Logger, id int64, st export.Status, errID, errMessage string) {
	if err := r.store.Stop(ctx, id, st, errID, errMessage); err != nil {
		log.ErrorContext(ctx, "stop export job failed", slog.String("status", string(st)), slog.Any("err", err))
	}
}

func (r *Runner) runSweeper(ctx context.Context) {
	ticker := time.NewTicker(exportSweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.sweep(ctx)
		}
	}
}

func (r *Runner) sweep(ctx context.Context) {
	now := time.Now()

	if n, err := r.store.ExpirePaused(ctx, now.Add(-export.PausedTTL)); err != nil {
		r.log.ErrorContext(ctx, "expire paused exports failed", slog.Any("err", err))
	} else if n > 0 {
		r.log.InfoContext(ctx, "expired paused exports", slog.Int64("count", n))
	}

	r.cancelLoggedOut(ctx)

	if _, err := r.store.PurgeCompleted(ctx, now.Add(-export.ResultTTL)); err != nil {
		r.log.ErrorContext(ctx, "purge completed exports failed", slog.Any("err", err))
	}
}

func (r *Runner) cancelLoggedOut(ctx context.Context) {
	tokens, err := r.store.ListPausedTokens(ctx, exportPausedTokenBatch)
	if err != nil {
		r.log.ErrorContext(ctx, "list paused exports failed", slog.Any("err", err))

		return
	}

	for _, t := range tokens {
		_, err := r.auth.UserInfo(withAccessToken(ctx, t.Token), &authmodel.UserinfoRequest{})
		if status.Code(err) != codes.Unauthenticated {
			continue
		}

		if err := r.store.CancelPaused(ctx, t.JobID, export.ErrIDSessionLost, "the user session has ended"); err != nil {
			r.log.ErrorContext(ctx, "cancel paused export failed", slog.Int64("export_id", t.JobID), slog.Any("err", err))
		}
	}
}

func NewCasesSource(client cases.CasesClient) *CasesSource {
	return &CasesSource{client: client}
}

func NewRunner(s store.ExportStore, sources map[export.Type]Source, auth authclient.AuthClient, log *slog.Logger) *Runner {
	return &Runner{store: s, sources: sources, auth: auth, log: log}
}

func (r *Runner) Start(ctx context.Context, workers int) {
	for range workers {
		go r.runWorker(ctx)
	}

	go r.runSweeper(ctx)
}
