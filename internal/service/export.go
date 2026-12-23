package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/domain/model/options"
	"github.com/webitel/media-exporter/internal/errors"
	"github.com/webitel/media-exporter/internal/store"
)

const accessTokenHeader = "x-webitel-access"

type ExportService interface {
	Create(ctx context.Context, opts *options.CreateOptions, req *CreateExportRequest) (*export.Job, error)
	Get(ctx context.Context, opts *options.SearchOptions, id int64) (*export.Job, error)
	ListActive(ctx context.Context, opts *options.SearchOptions, typ export.Type) ([]*export.Job, error)
	Pause(ctx context.Context, opts *options.UpdateOptions, id int64) (*export.Job, error)
	Resume(ctx context.Context, opts *options.UpdateOptions, id int64) (*export.Job, error)
	Cancel(ctx context.Context, opts *options.UpdateOptions, id int64) (*export.Job, error)
	PrepareDownload(ctx context.Context, opts *options.SearchOptions, id int64) (*export.Job, error)
	Download(ctx context.Context, opts *options.SearchOptions, job *export.Job, w io.Writer) error
}

type CreateExportRequest struct {
	Type      export.Type
	Format    export.Format
	Separator string
	Params    []byte
}

type ExportServiceImpl struct {
	store store.ExportStore
	log   *slog.Logger
}

func NewExportService(s store.ExportStore, log *slog.Logger) (ExportService, error) {
	if s == nil {
		return nil, errors.Internal("export store is nil in ExportService")
	}

	return &ExportServiceImpl{store: s, log: log}, nil
}

func exportError(id, msg string, code codes.Code) error {
	return errors.New(msg, errors.WithID(id), errors.WithCode(code))
}

func (s *ExportServiceImpl) Create(ctx context.Context, opts *options.CreateOptions, req *CreateExportRequest) (*export.Job, error) {
	if req.Type != export.TypeCases {
		return nil, exportError(export.ErrIDTypeInvalid, "export type is not supported", codes.InvalidArgument)
	}

	if req.Format != export.FormatCSV && req.Format != export.FormatXLSX {
		return nil, exportError(export.ErrIDFormatInvalid, "export format must be csv or xlsx", codes.InvalidArgument)
	}

	params, err := normalizeExportParams(req.Params)
	if err != nil {
		return nil, err
	}

	token, err := accessToken(ctx)
	if err != nil {
		return nil, err
	}

	job, err := s.store.Create(opts, &export.NewJob{
		Type:      req.Type,
		Format:    req.Format,
		Separator: req.Separator,
		Params:    params,
		Token:     token,
	})
	if errors.Is(err, store.ErrExportAlreadyActive) {
		return nil, exportError(export.ErrIDAlreadyActive, "an export of this type is already in progress or paused", codes.Aborted)
	}

	if err != nil {
		return nil, err
	}

	return job, nil
}

func normalizeExportParams(params []byte) ([]byte, error) {
	params = bytes.TrimSpace(params)
	if len(params) == 0 {
		return []byte("{}"), nil
	}

	var obj map[string]any
	if err := json.Unmarshal(params, &obj); err != nil || obj == nil {
		return nil, exportError(export.ErrIDParamsInvalid, "export params must be a JSON object", codes.InvalidArgument)
	}

	return params, nil
}

func accessToken(ctx context.Context) (string, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get(accessTokenHeader); len(v) > 0 && strings.TrimSpace(v[0]) != "" {
		return strings.TrimSpace(v[0]), nil
	}

	return "", exportError(export.ErrIDSessionLost, "access token is required to run an export", codes.Unauthenticated)
}

func (s *ExportServiceImpl) Get(_ context.Context, opts *options.SearchOptions, id int64) (*export.Job, error) {
	job, err := s.store.Get(opts, id)
	if errors.Is(err, store.ErrExportNotFound) {
		return nil, exportError(export.ErrIDNotFound, "export not found", codes.NotFound)
	}

	if err != nil {
		return nil, err
	}

	return job, nil
}

func (s *ExportServiceImpl) ListActive(_ context.Context, opts *options.SearchOptions, typ export.Type) ([]*export.Job, error) {
	return s.store.ListActive(opts, typ)
}

func (s *ExportServiceImpl) Pause(ctx context.Context, opts *options.UpdateOptions, id int64) (*export.Job, error) {
	job, err := s.store.Pause(opts, id)

	return s.transitioned(ctx, opts, id, job, err, "only an in-progress export can be paused")
}

func (s *ExportServiceImpl) Resume(ctx context.Context, opts *options.UpdateOptions, id int64) (*export.Job, error) {
	token, err := accessToken(ctx)
	if err != nil {
		return nil, err
	}

	job, err := s.store.Resume(opts, id, token)

	return s.transitioned(ctx, opts, id, job, err, "only a paused, not expired export can be resumed")
}

func (s *ExportServiceImpl) Cancel(ctx context.Context, opts *options.UpdateOptions, id int64) (*export.Job, error) {
	job, err := s.store.Cancel(opts, id)

	return s.transitioned(ctx, opts, id, job, err, "only an in-progress or paused export can be canceled")
}

func (s *ExportServiceImpl) transitioned(
	ctx context.Context,
	opts *options.UpdateOptions,
	id int64,
	job *export.Job,
	err error,
	invalidStateMsg string,
) (*export.Job, error) {
	if !errors.Is(err, store.ErrExportNotFound) {
		return job, err
	}

	if _, err = s.Get(ctx, &options.SearchOptions{Context: opts.Context, Time: opts.Time, Auth: opts.Auth}, id); err != nil {
		return nil, err
	}

	return nil, exportError(export.ErrIDInvalidState, invalidStateMsg, codes.Aborted)
}

func (s *ExportServiceImpl) PrepareDownload(ctx context.Context, opts *options.SearchOptions, id int64) (*export.Job, error) {
	job, err := s.Get(ctx, opts, id)
	if err != nil {
		return nil, err
	}

	if job.Status != export.StatusCompleted {
		return nil, exportError(export.ErrIDInvalidState, "only a completed export can be downloaded", codes.Aborted)
	}

	if job.CompletedAt == nil || job.CompletedAt.Before(opts.Time.Add(-export.ResultTTL)) {
		return nil, exportError(export.ErrIDGone, "the export file is no longer kept, start a new export", codes.NotFound)
	}

	return job, nil
}

func (s *ExportServiceImpl) Download(_ context.Context, opts *options.SearchOptions, job *export.Job, w io.Writer) error {
	if job.Format == export.FormatCSV && job.Separator == "" {
		_, err := s.store.ReadParts(opts, job.ID, func(data []byte) error {
			_, err := w.Write(data)

			return err
		})

		return err
	}

	pr, pw := io.Pipe()
	defer pr.Close()

	go func() {
		_, err := s.store.ReadParts(opts, job.ID, func(data []byte) error {
			_, err := pw.Write(data)

			return err
		})
		_ = pw.CloseWithError(err) // always returns nil
	}()

	switch job.Format {
	case export.FormatXLSX:
		return writeXLSX(pr, w)
	case export.FormatCSV:
		return writeSeparatedCSV(pr, job.Separator, w)
	}

	return exportError(export.ErrIDFormatInvalid, "export format must be csv or xlsx", codes.InvalidArgument)
}
