package grpc

import (
	"context"
	"io"
	"time"

	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"

	pdfapi "github.com/webitel/media-exporter/api/pdf"
	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/domain/model/options"
	"github.com/webitel/media-exporter/internal/errors"
	"github.com/webitel/media-exporter/internal/service"
)

type ExportHandler struct {
	pdfapi.UnimplementedExportServiceServer

	service service.ExportService
}

func NewExportHandler(s service.ExportService) (*ExportHandler, error) {
	if s == nil {
		return nil, errors.Internal("ExportService is nil")
	}

	return &ExportHandler{service: s}, nil
}

var (
	exportTypesToProto = map[export.Type]pdfapi.ExportType{
		export.TypeCases: pdfapi.ExportType_EXPORT_TYPE_CASES,
	}
	exportFormatsToProto = map[export.Format]pdfapi.ExportFormat{
		export.FormatCSV:  pdfapi.ExportFormat_EXPORT_FORMAT_CSV,
		export.FormatXLSX: pdfapi.ExportFormat_EXPORT_FORMAT_XLSX,
	}
	exportStatusesToProto = map[export.Status]pdfapi.ExportJobStatus{
		export.StatusInProgress: pdfapi.ExportJobStatus_EXPORT_JOB_STATUS_IN_PROGRESS,
		export.StatusPaused:     pdfapi.ExportJobStatus_EXPORT_JOB_STATUS_PAUSED,
		export.StatusCompleted:  pdfapi.ExportJobStatus_EXPORT_JOB_STATUS_COMPLETED,
		export.StatusFailed:     pdfapi.ExportJobStatus_EXPORT_JOB_STATUS_FAILED,
		export.StatusCanceled:   pdfapi.ExportJobStatus_EXPORT_JOB_STATUS_CANCELED,
		export.StatusExpired:    pdfapi.ExportJobStatus_EXPORT_JOB_STATUS_EXPIRED,
	}
)

func exportTypeFromProto(t pdfapi.ExportType) export.Type {
	for k, v := range exportTypesToProto {
		if v == t {
			return k
		}
	}

	return ""
}

func exportFormatFromProto(f pdfapi.ExportFormat) export.Format {
	for k, v := range exportFormatsToProto {
		if v == f {
			return k
		}
	}

	return ""
}

func unixMilli(t *time.Time) int64 {
	if t == nil {
		return 0
	}

	return t.UnixMilli()
}

func exportToProto(job *export.Job) *pdfapi.Export {
	out := &pdfapi.Export{
		Id:              job.ID,
		Type:            exportTypesToProto[job.Type],
		Format:          exportFormatsToProto[job.Format],
		Status:          exportStatusesToProto[job.Status],
		Processed:       job.Processed,
		CancelRequested: job.CancelRequested,
		CreatedAt:       job.CreatedAt.UnixMilli(),
		UpdatedAt:       job.UpdatedAt.UnixMilli(),
		PausedAt:        unixMilli(job.PausedAt),
		ExpiresAt:       unixMilli(job.ExpiresAt()),
		FileName:        job.FileName(),
	}

	if job.ErrorID != "" {
		out.Error = &pdfapi.ExportError{Id: job.ErrorID, Message: job.ErrorMessage}
	}

	return out
}

func (h *ExportHandler) CreateExport(ctx context.Context, req *pdfapi.CreateExportRequest) (*pdfapi.Export, error) {
	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return nil, err
	}

	var params []byte

	if req.GetParams() != nil {
		if params, err = protojson.Marshal(req.GetParams()); err != nil {
			return nil, errors.BadRequest("export params are invalid", errors.WithID(export.ErrIDParamsInvalid))
		}
	}

	job, err := h.service.Create(ctx, opts, &service.CreateExportRequest{
		Type:      exportTypeFromProto(req.GetType()),
		Format:    exportFormatFromProto(req.GetFormat()),
		Separator: req.GetSeparator(),
		Params:    params,
	})
	if err != nil {
		return nil, err
	}

	return exportToProto(job), nil
}

func (h *ExportHandler) ListActiveExports(ctx context.Context, req *pdfapi.ListActiveExportsRequest) (*pdfapi.ListActiveExportsResponse, error) {
	opts, err := options.NewSearchOptions(ctx)
	if err != nil {
		return nil, err
	}

	jobs, err := h.service.ListActive(ctx, opts, exportTypeFromProto(req.GetType()))
	if err != nil {
		return nil, err
	}

	items := make([]*pdfapi.Export, 0, len(jobs))
	for _, job := range jobs {
		items = append(items, exportToProto(job))
	}

	return &pdfapi.ListActiveExportsResponse{Items: items}, nil
}

func (h *ExportHandler) GetExport(ctx context.Context, req *pdfapi.GetExportRequest) (*pdfapi.Export, error) {
	opts, err := options.NewSearchOptions(ctx)
	if err != nil {
		return nil, err
	}

	job, err := h.service.Get(ctx, opts, req.GetId())
	if err != nil {
		return nil, err
	}

	return exportToProto(job), nil
}

func (h *ExportHandler) PauseExport(ctx context.Context, req *pdfapi.PauseExportRequest) (*pdfapi.Export, error) {
	return h.update(ctx, req.GetId(), h.service.Pause)
}

func (h *ExportHandler) ResumeExport(ctx context.Context, req *pdfapi.ResumeExportRequest) (*pdfapi.Export, error) {
	return h.update(ctx, req.GetId(), h.service.Resume)
}

func (h *ExportHandler) CancelExport(ctx context.Context, req *pdfapi.CancelExportRequest) (*pdfapi.Export, error) {
	return h.update(ctx, req.GetId(), h.service.Cancel)
}

func (h *ExportHandler) update(
	ctx context.Context,
	id int64,
	fn func(context.Context, *options.UpdateOptions, int64) (*export.Job, error),
) (*pdfapi.Export, error) {
	opts, err := options.NewUpdateOptions(ctx)
	if err != nil {
		return nil, err
	}

	job, err := fn(ctx, opts, id)
	if err != nil {
		return nil, err
	}

	return exportToProto(job), nil
}

func (h *ExportHandler) DownloadExport(req *pdfapi.DownloadExportRequest, stream pdfapi.ExportService_DownloadExportServer) error {
	ctx := stream.Context()

	opts, err := options.NewSearchOptions(ctx)
	if err != nil {
		return err
	}

	job, err := h.service.PrepareDownload(ctx, opts, req.GetId())
	if err != nil {
		return err
	}

	if err := googlegrpc.SetHeader(ctx, metadata.Pairs("filename", job.FileName(), "format", string(job.Format))); err != nil {
		return err
	}

	w := &splitWriter{
		w: &chunkWriter{
			send: func(chunk []byte) error {
				return stream.Send(&pdfapi.DownloadExportResponse{Data: chunk})
			},
		},
		size: exportDownloadChunkSize,
	}

	return h.service.Download(ctx, opts, job, w)
}

const exportDownloadChunkSize = 64 << 10

type splitWriter struct {
	w    io.Writer
	size int
}

func (s *splitWriter) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += s.size {
		if _, err := s.w.Write(p[off:min(off+s.size, len(p))]); err != nil {
			return off, err
		}
	}

	return len(p), nil
}
