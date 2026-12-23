package store

import (
	"context"
	"errors"
	"time"

	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/domain/model/options"
	domain "github.com/webitel/media-exporter/internal/domain/model/pdf"
)

type Store interface {
	Pdf() PdfStore
	Export() ExportStore

	// ------------ Database Management ------------ //
	Open() error
	Close() error
}

type PdfStore interface {
	// InsertPdfExportHistory adds a new record to the export history table.
	// Used by both screenrecordings and calls.
	InsertPdfExportHistory(opts *options.CreateOptions, input *domain.NewExportHistory) (int64, error)

	// UpdatePdfExportStatus updates the processing status and final file reference.
	UpdatePdfExportStatus(input *domain.UpdateExportStatus) error

	// GetPdfExportHistory retrieves paginated history for screenrecordings by AgentID.
	GetPdfExportHistory(req *domain.PdfHistoryRequestOptions) (*domain.HistoryResponse, error)

	// GetCallPdfExportHistory retrieves paginated history for calls by CallID.
	GetCallPdfExportHistory(req *domain.CallHistoryRequestOptions) (*domain.HistoryResponse, error)

	// ListDonePdfExports retrieves all completed PDF exports of an agent that still have a stored file.
	ListDonePdfExports(opts *options.CreateOptions, req *domain.PdfArchiveRequestOptions) ([]*domain.HistoryRecord, error)

	// DeletePdfExportRecord removes a specific record from the history.
	DeletePdfExportRecord(opts *options.DeleteOptions, recordID int64) error

	// GetPlaybackPeriodDays returns the time-limited playback period of the domain, 0 when it is not set.
	GetPlaybackPeriodDays(ctx context.Context, domainID int64) (int64, error)
}

var (
	ErrExportAlreadyActive = errors.New("export job of this type is already active")
	ErrExportNotFound      = errors.New("export job not found")
)

type ExportStore interface {
	Create(opts *options.CreateOptions, job *export.NewJob) (*export.Job, error)
	Get(opts *options.SearchOptions, id int64) (*export.Job, error)
	ListActive(opts *options.SearchOptions, typ export.Type) ([]*export.Job, error)
	Pause(opts *options.UpdateOptions, id int64) (*export.Job, error)
	Resume(opts *options.UpdateOptions, id int64, token string) (*export.Job, error)
	Cancel(opts *options.UpdateOptions, id int64) (*export.Job, error)
	ReadParts(opts *options.SearchOptions, id int64, fn func(data []byte) error) (int, error)

	Claim(ctx context.Context, lockFor time.Duration) (*export.ClaimedJob, error)
	SavePage(ctx context.Context, id int64, page int32, data []byte, count int64, lockFor time.Duration) (saved, cancelRequested bool, err error)
	Complete(ctx context.Context, id int64) error
	Stop(ctx context.Context, id int64, status export.Status, errID, errMessage string) error

	ExpirePaused(ctx context.Context, pausedBefore time.Time) (int64, error)
	ListPausedTokens(ctx context.Context, limit int) ([]export.PausedToken, error)
	CancelPaused(ctx context.Context, id int64, errID, errMessage string) error
	PurgeCompleted(ctx context.Context, completedBefore time.Time) (int64, error)
}
