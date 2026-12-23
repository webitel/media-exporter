package service

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"google.golang.org/grpc/metadata"

	"github.com/webitel/media-exporter/auth"
	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/domain/model/options"
	"github.com/webitel/media-exporter/internal/errors"
	"github.com/webitel/media-exporter/internal/store"
)

type exportAuth struct {
	auth.Auther
}

func (exportAuth) GetDomainId() int64 { return 7 }
func (exportAuth) GetUserId() int64   { return 11 }

type fakeExportStore struct {
	store.ExportStore

	created   *export.NewJob
	createErr error
	updated   *export.Job
	got       *export.Job
	token     string
	parts     [][]byte
}

func (f *fakeExportStore) Create(_ *options.CreateOptions, job *export.NewJob) (*export.Job, error) {
	f.created = job
	if f.createErr != nil {
		return nil, f.createErr
	}

	return &export.Job{ID: 1, Type: job.Type, Format: job.Format, Status: export.StatusInProgress}, nil
}

func (f *fakeExportStore) Get(_ *options.SearchOptions, _ int64) (*export.Job, error) {
	return found(f.got)
}

func (f *fakeExportStore) Pause(_ *options.UpdateOptions, _ int64) (*export.Job, error) {
	return found(f.updated)
}

func (f *fakeExportStore) Resume(_ *options.UpdateOptions, _ int64, token string) (*export.Job, error) {
	f.token = token

	return found(f.updated)
}

func (f *fakeExportStore) Cancel(_ *options.UpdateOptions, _ int64) (*export.Job, error) {
	return found(f.updated)
}

func (f *fakeExportStore) ReadParts(_ *options.SearchOptions, _ int64, fn func([]byte) error) (int, error) {
	for _, p := range f.parts {
		if err := fn(p); err != nil {
			return 0, err
		}
	}

	return len(f.parts), nil
}

func withToken(ctx context.Context, token string) context.Context {
	return metadata.NewIncomingContext(ctx, metadata.Pairs(accessTokenHeader, token))
}

func newTestExportService(t *testing.T, s *fakeExportStore) ExportService {
	t.Helper()

	svc, err := NewExportService(s, slog.Default())
	if err != nil {
		t.Fatalf("NewExportService: %v", err)
	}

	return svc
}

func TestExportCreate(t *testing.T) {
	tests := []struct {
		name       string
		token      string
		req        CreateExportRequest
		createErr  error
		wantErrID  string
		wantParams string
	}{
		{
			name:       "empty params default to an object",
			token:      "tkn",
			req:        CreateExportRequest{Type: export.TypeCases, Format: export.FormatCSV},
			wantParams: "{}",
		},
		{
			name:       "params kept",
			token:      "tkn",
			req:        CreateExportRequest{Type: export.TypeCases, Format: export.FormatXLSX, Params: []byte(`{"q":"a"}`)},
			wantParams: `{"q":"a"}`,
		},
		{
			name:      "unknown type",
			token:     "tkn",
			req:       CreateExportRequest{Type: "agents", Format: export.FormatCSV},
			wantErrID: export.ErrIDTypeInvalid,
		},
		{
			name:      "unknown format",
			token:     "tkn",
			req:       CreateExportRequest{Type: export.TypeCases, Format: "pdf"},
			wantErrID: export.ErrIDFormatInvalid,
		},
		{
			name:      "params not an object",
			token:     "tkn",
			req:       CreateExportRequest{Type: export.TypeCases, Format: export.FormatCSV, Params: []byte(`[1]`)},
			wantErrID: export.ErrIDParamsInvalid,
		},
		{
			name:      "no access token",
			req:       CreateExportRequest{Type: export.TypeCases, Format: export.FormatCSV},
			wantErrID: export.ErrIDSessionLost,
		},
		{
			name:      "active export of the type exists",
			token:     "tkn",
			req:       CreateExportRequest{Type: export.TypeCases, Format: export.FormatCSV},
			createErr: store.ErrExportAlreadyActive,
			wantErrID: export.ErrIDAlreadyActive,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeExportStore{createErr: tc.createErr}
			ctx := t.Context()

			if tc.token != "" {
				ctx = withToken(ctx, tc.token)
			}

			job, err := newTestExportService(t, s).Create(ctx, &options.CreateOptions{Context: ctx, Auth: exportAuth{}}, &tc.req)
			if got := errors.ID(err); got != tc.wantErrID {
				t.Fatalf("error id = %q (%v), want %q", got, err, tc.wantErrID)
			}

			if tc.wantErrID != "" {
				return
			}

			if job == nil || string(s.created.Params) != tc.wantParams || s.created.Token != tc.token {
				t.Fatalf("created = %+v, want params %s and token %s", s.created, tc.wantParams, tc.token)
			}
		})
	}
}

func TestExportTransitions(t *testing.T) {
	transitioned := &export.Job{ID: 5, Status: export.StatusPaused}
	completed := &export.Job{ID: 5, Status: export.StatusCompleted}

	tests := []struct {
		name      string
		op        string
		token     string
		updated   *export.Job
		got       *export.Job
		wantErrID string
	}{
		{name: "pause applied", op: "pause", updated: transitioned},
		{name: "pause of completed export", op: "pause", got: completed, wantErrID: export.ErrIDInvalidState},
		{name: "pause of foreign or missing export", op: "pause", wantErrID: export.ErrIDNotFound},
		{name: "resume applied with the caller token", op: "resume", token: "new", updated: transitioned},
		{name: "resume without token", op: "resume", updated: transitioned, wantErrID: export.ErrIDSessionLost},
		{name: "resume of expired or running export", op: "resume", token: "new", got: completed, wantErrID: export.ErrIDInvalidState},
		{name: "cancel applied", op: "cancel", updated: transitioned},
		{name: "cancel of finished export", op: "cancel", got: completed, wantErrID: export.ErrIDInvalidState},
		{name: "cancel of missing export", op: "cancel", wantErrID: export.ErrIDNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &fakeExportStore{updated: tc.updated, got: tc.got}
			svc := newTestExportService(t, s)
			ctx := t.Context()

			if tc.token != "" {
				ctx = withToken(ctx, tc.token)
			}

			opts := &options.UpdateOptions{Context: ctx, Auth: exportAuth{}}

			var (
				job *export.Job
				err error
			)

			switch tc.op {
			case "pause":
				job, err = svc.Pause(ctx, opts, 5)
			case "resume":
				job, err = svc.Resume(ctx, opts, 5)
			case "cancel":
				job, err = svc.Cancel(ctx, opts, 5)
			}

			if got := errors.ID(err); got != tc.wantErrID {
				t.Fatalf("error id = %q (%v), want %q", got, err, tc.wantErrID)
			}

			if tc.wantErrID == "" && job != tc.updated {
				t.Fatalf("job = %+v, want %+v", job, tc.updated)
			}

			if tc.op == "resume" && tc.wantErrID == "" && s.token != tc.token {
				t.Fatalf("resume token = %q, want %q", s.token, tc.token)
			}
		})
	}
}

func TestExportPrepareDownload(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-time.Hour)
	old := now.Add(-export.ResultTTL - time.Minute)

	tests := []struct {
		name      string
		job       *export.Job
		wantErrID string
	}{
		{name: "completed recently", job: &export.Job{Status: export.StatusCompleted, CompletedAt: &recent}},
		{name: "still running", job: &export.Job{Status: export.StatusInProgress}, wantErrID: export.ErrIDInvalidState},
		{name: "canceled", job: &export.Job{Status: export.StatusCanceled}, wantErrID: export.ErrIDInvalidState},
		{name: "result purged", job: &export.Job{Status: export.StatusCompleted, CompletedAt: &old}, wantErrID: export.ErrIDGone},
		{name: "missing", wantErrID: export.ErrIDNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			_, err := newTestExportService(t, &fakeExportStore{got: tc.job}).
				PrepareDownload(ctx, &options.SearchOptions{Context: ctx, Time: now, Auth: exportAuth{}}, 1)

			if got := errors.ID(err); got != tc.wantErrID {
				t.Fatalf("error id = %q (%v), want %q", got, err, tc.wantErrID)
			}
		})
	}
}

func TestExportDownload(t *testing.T) {
	parts := [][]byte{
		[]byte("\uFEFFname,description\ncase 1,\"line one\nline, two\"\n"),
		[]byte("case 2,plain\n"),
	}

	tests := []struct {
		name      string
		format    export.Format
		separator string
		want      string
		wantRows  [][]string
	}{
		{
			name:   "csv streams the parts as they are",
			format: export.FormatCSV,
			want:   string(parts[0]) + string(parts[1]),
		},
		{
			name:      "csv with a separator joins fields unquoted",
			format:    export.FormatCSV,
			separator: ";",
			want:      "\uFEFFname;description\ncase 1;line one\nline, two\ncase 2;plain\n",
		},
		{
			name:   "xlsx keeps multi-line values in one cell",
			format: export.FormatXLSX,
			wantRows: [][]string{
				{"name", "description"},
				{"case 1", "line one\nline, two"},
				{"case 2", "plain"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			job := &export.Job{ID: 1, Format: tc.format, Separator: tc.separator}

			var out bytes.Buffer

			err := newTestExportService(t, &fakeExportStore{parts: parts}).
				Download(ctx, &options.SearchOptions{Context: ctx, Auth: exportAuth{}}, job, &out)
			if err != nil {
				t.Fatalf("Download: %v", err)
			}

			if tc.wantRows == nil {
				if out.String() != tc.want {
					t.Fatalf("output = %q, want %q", out.String(), tc.want)
				}

				return
			}

			assertXLSXRows(t, &out, tc.wantRows)
		})
	}
}

func assertXLSXRows(t *testing.T, r io.Reader, want [][]string) {
	t.Helper()

	f, err := excelize.OpenReader(r)
	if err != nil {
		t.Fatalf("open xlsx: %v", err)
	}
	defer f.Close()

	rows, err := f.GetRows(f.GetSheetName(0))
	if err != nil {
		t.Fatalf("read xlsx rows: %v", err)
	}

	if len(rows) != len(want) {
		t.Fatalf("rows = %q, want %q", rows, want)
	}

	for i := range want {
		if len(rows[i]) != len(want[i]) {
			t.Fatalf("row %d = %q, want %q", i, rows[i], want[i])
		}

		for j := range want[i] {
			if rows[i][j] != want[i][j] {
				t.Fatalf("row %d = %q, want %q", i, rows[i], want[i])
			}
		}
	}
}

func found(job *export.Job) (*export.Job, error) {
	if job == nil {
		return nil, store.ErrExportNotFound
	}

	return job, nil
}
