package grpc

import (
	"context"

	pdfapi "github.com/webitel/media-exporter/api/pdf"
	"github.com/webitel/media-exporter/internal/domain/model/options"
	domain "github.com/webitel/media-exporter/internal/domain/model/pdf"
	"github.com/webitel/media-exporter/internal/service"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/webitel/media-exporter/internal/errors"
)

type PdfHandler struct {
	service service.PdfService
	pdfapi.UnimplementedPdfServiceServer
}

func NewPdfHandler(service service.PdfService) (*PdfHandler, error) {
	if service == nil {
		return nil, errors.Internal("PdfService or storageClient is nil")
	}
	return &PdfHandler{
		service: service,
	}, nil
}

// --- Screenrecording Exports ---

func (h *PdfHandler) CreateScreenrecordingExport(ctx context.Context, req *pdfapi.CreateScreenrecordingRequest) (*pdfapi.ExportTask, error) {
	if req.AgentId == 0 {
		return nil, status.Error(codes.InvalidArgument, "agent_id is required")
	}

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return nil, err
	}

	metadata, err := h.service.GenerateExport(ctx, opts, &domain.GenerateExportRequest{
		AgentID: req.AgentId,
		FileIDs: req.FileIds,
		From:    req.From,
		To:      req.To,
		Sort:    req.Sort,
	})
	if err != nil {
		return nil, err
	}

	return &pdfapi.ExportTask{
		TaskId:   metadata.TaskID,
		FileName: metadata.FileName,
		MimeType: metadata.MimeType,
		Status:   mapDomainStatusToProto(metadata.Status),
		Size:     metadata.Size,
	}, nil
}

func (h *PdfHandler) ListScreenrecordingExports(ctx context.Context, req *pdfapi.ListScreenrecordingHistoryRequest) (*pdfapi.ListExportsResponse, error) {
	if req.AgentId == 0 {
		return nil, status.Error(codes.InvalidArgument, "agent_id is required")
	}

	internalResponse, err := h.service.GetHistory(ctx, &domain.PdfHistoryRequestOptions{
		AgentID: req.AgentId,
		Page:    req.Page,
		Size:    req.Size,
		Sort:    req.Sort,
		From:    req.GetUploadedAt().GetFrom(),
		To:      req.GetUploadedAt().GetTo(),
	})
	if err != nil {
		return nil, err
	}

	return convertToProtoHistoryResponse(internalResponse, int64(req.Size), int64(req.Page)), nil
}

// --- Call Exports ---

func (h *PdfHandler) CreateCallExport(ctx context.Context, req *pdfapi.CreateCallExportRequest) (*pdfapi.ExportTask, error) {
	if req.CallId == "" {
		return nil, status.Error(codes.InvalidArgument, "call_id is required")
	}

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return nil, err
	}

	metadata, err := h.service.GenerateCallExport(ctx, opts, &domain.GenerateCallExportRequest{
		CallID:  req.CallId,
		FileIDs: req.FileIds,
		From:    req.From,
		To:      req.To,
	})
	if err != nil {
		return nil, err
	}

	return &pdfapi.ExportTask{
		TaskId:   metadata.TaskID,
		FileName: metadata.FileName,
		MimeType: metadata.MimeType,
		Status:   mapDomainStatusToProto(metadata.Status),
		Size:     metadata.Size,
	}, nil
}

func (h *PdfHandler) ListCallExports(ctx context.Context, req *pdfapi.ListCallHistoryRequest) (*pdfapi.ListExportsResponse, error) {
	if req.CallId == "" {
		return nil, status.Error(codes.InvalidArgument, "call_id is required")
	}

	internalResponse, err := h.service.GetCallHistory(ctx, &domain.CallHistoryRequestOptions{
		CallID: req.CallId,
		Page:   req.Page,
		Size:   req.Size,
		Sort:   req.Sort,
		From:   req.GetUploadedAt().GetFrom(),
		To:     req.GetUploadedAt().GetTo(),
	})
	if err != nil {
		return nil, err
	}

	return convertToProtoHistoryResponse(internalResponse, int64(req.Size), int64(req.Page)), nil
}

// --- Call Archive (ZIP) Exports ---

func (h *PdfHandler) DownloadCallArchive(req *pdfapi.DownloadCallArchiveRequest, stream pdfapi.PdfService_DownloadCallArchiveServer) error {
	if req.CallId == "" {
		return status.Error(codes.InvalidArgument, "call_id is required")
	}

	ctx := stream.Context()

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return err
	}

	archiveMeta, err := h.service.PrepareCallArchiveMetadata(ctx, &domain.DownloadCallArchiveRequest{
		CallID:  req.GetCallId(),
		FileIDs: req.GetFileIds(),
	})
	if err != nil {
		return err
	}

	// Sent as gRPC response headers (before any data frame)
	if err := googlegrpc.SetHeader(ctx, metadata.Pairs("filename", archiveMeta.Name, "format", "zip")); err != nil {
		return err
	}

	w := &chunkWriter{
		send: func(chunk []byte) error {
			return stream.Send(&pdfapi.DownloadCallArchiveResponse{Data: chunk})
		},
	}

	return h.service.DownloadCallArchive(ctx, opts, &domain.DownloadCallArchiveRequest{
		CallID:  req.GetCallId(),
		FileIDs: req.GetFileIds(),
	}, w)
}

// chunkWriter adapts a gRPC stream sender to the io.Writer expected by the ZIP service.
type chunkWriter struct {
	send func([]byte) error
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	chunk := append([]byte(nil), p...)

	if err := w.send(chunk); err != nil {
		return 0, err
	}

	return len(p), nil
}

// --- Screenrecording Archive (ZIP) Exports ---

func (h *PdfHandler) DownloadScreenrecordingArchive(req *pdfapi.DownloadScreenrecordingArchiveRequest, stream pdfapi.PdfService_DownloadScreenrecordingArchiveServer) error {
	if req.GetAgentId() == 0 {
		return status.Error(codes.InvalidArgument, "agent_id is required")
	}

	ctx := stream.Context()

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return err
	}

	if !service.CanDownloadRecords(opts.Auth) {
		return service.ErrDownloadRecordsForbidden()
	}

	archiveRequest := &domain.DownloadScreenrecordingArchiveRequest{
		AgentID: req.GetAgentId(),
		FileIDs: req.GetFileIds(),
		From:    req.GetFrom(),
		To:      req.GetTo(),
	}

	archiveMeta, err := h.service.PrepareScreenrecordingArchiveMetadata(ctx, archiveRequest)
	if err != nil {
		return err
	}

	// Send download metadata before the first archive chunk.
	if err := googlegrpc.SetHeader(
		ctx,
		metadata.Pairs(
			"filename", archiveMeta.Name,
			"format", "zip",
		),
	); err != nil {
		return err
	}

	w := &chunkWriter{
		send: func(chunk []byte) error {
			return stream.Send(&pdfapi.DownloadScreenrecordingArchiveResponse{Data: chunk})
		},
	}

	return h.service.DownloadScreenrecordingArchive(ctx, opts, archiveRequest, w)
}

// --- Screenshot Archive (ZIP) Exports ---

func (h *PdfHandler) DownloadScreenshotArchive(req *pdfapi.DownloadScreenshotArchiveRequest, stream pdfapi.PdfService_DownloadScreenshotArchiveServer) error {
	if req.GetAgentId() == 0 {
		return errors.BadRequest("agent_id is required")
	}

	ctx := stream.Context()

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return err
	}

	archiveRequest := &domain.DownloadScreenshotArchiveRequest{
		AgentID: req.GetAgentId(),
		FileIDs: req.GetFileIds(),
		From:    req.GetFrom(),
		To:      req.GetTo(),
	}

	archiveMeta, err := h.service.PrepareScreenshotArchiveMetadata(ctx, archiveRequest)
	if err != nil {
		return err
	}

	if err := googlegrpc.SetHeader(ctx, metadata.Pairs("filename", archiveMeta.Name, "format", "zip")); err != nil {
		return err
	}

	w := &chunkWriter{
		send: func(chunk []byte) error {
			return stream.Send(&pdfapi.DownloadScreenshotArchiveResponse{Data: chunk})
		},
	}

	return h.service.DownloadScreenshotArchive(ctx, opts, archiveRequest, w)
}

// --- PDF Archive (ZIP) Exports ---

func (h *PdfHandler) DownloadPdfArchive(req *pdfapi.DownloadPdfArchiveRequest, stream pdfapi.PdfService_DownloadPdfArchiveServer) error {
	if req.GetAgentId() == 0 {
		return errors.BadRequest("agent_id is required")
	}

	ctx := stream.Context()

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return err
	}

	archiveRequest := &domain.DownloadPdfArchiveRequest{
		AgentID: req.GetAgentId(),
		FileIDs: req.GetFileIds(),
		From:    req.GetFrom(),
		To:      req.GetTo(),
	}

	archiveMeta, err := h.service.PreparePdfArchiveMetadata(ctx, archiveRequest)
	if err != nil {
		return err
	}

	if err := googlegrpc.SetHeader(ctx, metadata.Pairs("filename", archiveMeta.Name, "format", "zip")); err != nil {
		return err
	}

	w := &chunkWriter{
		send: func(chunk []byte) error {
			return stream.Send(&pdfapi.DownloadPdfArchiveResponse{Data: chunk})
		},
	}

	return h.service.DownloadPdfArchive(ctx, opts, archiveRequest, w)
}

// --- Call Screenrecording Archive (ZIP) Exports ---

func (h *PdfHandler) DownloadCallScreenrecordingArchive(req *pdfapi.DownloadCallScreenrecordingArchiveRequest, stream pdfapi.PdfService_DownloadCallScreenrecordingArchiveServer) error {
	if req.GetCallId() == "" {
		return errors.BadRequest("call_id is required")
	}

	ctx := stream.Context()

	opts, err := options.NewCreateOptions(ctx)
	if err != nil {
		return err
	}

	if !service.CanDownloadRecords(opts.Auth) {
		return service.ErrDownloadRecordsForbidden()
	}

	archiveRequest := &domain.DownloadCallScreenrecordingArchiveRequest{
		CallID:  req.GetCallId(),
		FileIDs: req.GetFileIds(),
		From:    req.GetFrom(),
		To:      req.GetTo(),
	}

	archiveMeta, err := h.service.PrepareCallScreenrecordingArchiveMetadata(ctx, archiveRequest)
	if err != nil {
		return err
	}

	if err := googlegrpc.SetHeader(ctx, metadata.Pairs("filename", archiveMeta.Name, "format", "zip")); err != nil {
		return err
	}

	w := &chunkWriter{
		send: func(chunk []byte) error {
			return stream.Send(&pdfapi.DownloadCallScreenrecordingArchiveResponse{Data: chunk})
		},
	}

	return h.service.DownloadCallScreenrecordingArchive(ctx, opts, archiveRequest, w)
}

// --- General Operations ---

func (h *PdfHandler) DeleteExport(ctx context.Context, req *pdfapi.DeleteExportRequest) (*pdfapi.DeleteExportResponse, error) {
	if req.Id == 0 {
		return nil, status.Error(codes.InvalidArgument, "id is required")
	}

	opts, err := options.NewDeleteOptions(ctx, []int64{req.Id})
	if err != nil {
		return nil, err
	}

	err = h.service.DeleteRecord(ctx, opts, req.Id)
	if err != nil {
		return nil, err
	}
	return &pdfapi.DeleteExportResponse{Id: req.Id}, nil
}

// --- Mappers ---

func mapDomainStatusToProto(status string) pdfapi.ExportStatus {
	switch status {
	case "pending":
		return pdfapi.ExportStatus_PENDING
	case "processing":
		return pdfapi.ExportStatus_PROCESSING
	case "done":
		return pdfapi.ExportStatus_DONE
	case "failed":
		return pdfapi.ExportStatus_FAILED
	default:
		return pdfapi.ExportStatus_EXPORT_STATUS_UNSPECIFIED
	}
}

func convertToProtoHistoryResponse(internal *domain.HistoryResponse, limit, page int64) *pdfapi.ListExportsResponse {
	if internal == nil {
		return &pdfapi.ListExportsResponse{}
	}

	protoRecords := make([]*pdfapi.ExportRecord, len(internal.Data))
	for i, rec := range internal.Data {
		protoRecords[i] = &pdfapi.ExportRecord{
			Id:        rec.ID,
			Name:      rec.Name,
			FileId:    rec.FileID,
			MimeType:  rec.MimeType,
			CreatedAt: rec.CreatedAt,
			UpdatedAt: rec.UpdatedAt,
			CreatedBy: rec.CreatedBy,
			UpdatedBy: rec.UpdatedBy,
			Status:    mapDomainStatusToProto(rec.Status),
		}
	}
	hasNext := internal.Next

	return &pdfapi.ListExportsResponse{
		Page:  int32(page),
		Next:  hasNext,
		Items: protoRecords,
	}
}
