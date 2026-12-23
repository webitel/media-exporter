package exportjob

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	authclient "buf.build/gen/go/webitel/webitel-go/grpc/go/_gogrpc"
	authmodel "buf.build/gen/go/webitel/webitel-go/protocolbuffers/go"

	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/store"
)

type stopCall struct {
	id     int64
	status export.Status
	errID  string
}

type fakeStore struct {
	store.ExportStore

	cancelOnPage map[int32]bool
	notSaved     map[int32]bool
	savedPages   []int32
	completed    bool
	stops        []stopCall
	tokens       []export.PausedToken
	canceled     []int64
}

func (f *fakeStore) SavePage(_ context.Context, _ int64, page int32, _ []byte, _ int64, _ time.Duration) (bool, bool, error) {
	if f.notSaved[page] {
		return false, false, nil
	}

	f.savedPages = append(f.savedPages, page)

	return true, f.cancelOnPage[page], nil
}

func (f *fakeStore) Complete(_ context.Context, _ int64) error {
	f.completed = true

	return nil
}

func (f *fakeStore) Stop(_ context.Context, id int64, st export.Status, errID, _ string) error {
	f.stops = append(f.stops, stopCall{id: id, status: st, errID: errID})

	return nil
}

func (f *fakeStore) ListPausedTokens(_ context.Context, _ int) ([]export.PausedToken, error) {
	return f.tokens, nil
}

func (f *fakeStore) CancelPaused(_ context.Context, id int64, _, _ string) error {
	f.canceled = append(f.canceled, id)

	return nil
}

type fakeSource struct {
	lastPage int32
	errOn    map[int32]error
	fetched  []int32
}

func (s *fakeSource) FetchPage(_ context.Context, _ *export.ClaimedJob, page int32) (*export.Page, error) {
	s.fetched = append(s.fetched, page)
	if err := s.errOn[page]; err != nil {
		return nil, err
	}

	return &export.Page{Data: []byte("row\n"), Count: 1, Next: page < s.lastPage}, nil
}

func TestRunnerProcess(t *testing.T) {
	tests := []struct {
		name            string
		job             export.ClaimedJob
		source          *fakeSource
		store           *fakeStore
		wantFetched     []int32
		wantCompleted   bool
		wantStop        *stopCall
		unknownTypeOnly bool
	}{
		{
			name:          "all pages then completed",
			job:           export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 1}},
			source:        &fakeSource{lastPage: 3},
			store:         &fakeStore{},
			wantFetched:   []int32{1, 2, 3},
			wantCompleted: true,
		},
		{
			name:          "resumes from the saved page",
			job:           export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 3}},
			source:        &fakeSource{lastPage: 4},
			store:         &fakeStore{},
			wantFetched:   []int32{3, 4},
			wantCompleted: true,
		},
		{
			name:        "cancel requested stops at the next page boundary",
			job:         export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 1}},
			source:      &fakeSource{lastPage: 3},
			store:       &fakeStore{cancelOnPage: map[int32]bool{1: true}},
			wantFetched: []int32{1},
			wantStop:    &stopCall{id: 1, status: export.StatusCanceled},
		},
		{
			name:          "last page saved before the cancel completes the export",
			job:           export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 1}},
			source:        &fakeSource{lastPage: 2},
			store:         &fakeStore{cancelOnPage: map[int32]bool{2: true}},
			wantFetched:   []int32{1, 2},
			wantCompleted: true,
		},
		{
			name:        "paused while fetching drops the page and stops",
			job:         export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 1}},
			source:      &fakeSource{lastPage: 3},
			store:       &fakeStore{notSaved: map[int32]bool{2: true}},
			wantFetched: []int32{1, 2},
		},
		{
			name: "revoked session cancels the export",
			job:  export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 1}},
			source: &fakeSource{lastPage: 3, errOn: map[int32]error{
				2: status.Error(codes.Unauthenticated, "token revoked"),
			}},
			store:       &fakeStore{},
			wantFetched: []int32{1, 2},
			wantStop:    &stopCall{id: 1, status: export.StatusCanceled, errID: export.ErrIDSessionLost},
		},
		{
			name: "source error fails the export",
			job:  export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 1}},
			source: &fakeSource{lastPage: 3, errOn: map[int32]error{
				1: status.Error(codes.PermissionDenied, "export_data_grid permission required"),
			}},
			store:       &fakeStore{},
			wantFetched: []int32{1},
			wantStop:    &stopCall{id: 1, status: export.StatusFailed, errID: export.ErrIDSourceFailed},
		},
		{
			name:     "claimed with a pending cancel",
			job:      export.ClaimedJob{Job: export.Job{ID: 1, Type: export.TypeCases, NextPage: 2, CancelRequested: true}},
			source:   &fakeSource{lastPage: 3},
			store:    &fakeStore{},
			wantStop: &stopCall{id: 1, status: export.StatusCanceled},
		},
		{
			name:     "unknown type fails",
			job:      export.ClaimedJob{Job: export.Job{ID: 1, Type: "agents", NextPage: 1}},
			source:   &fakeSource{lastPage: 3},
			store:    &fakeStore{},
			wantStop: &stopCall{id: 1, status: export.StatusFailed, errID: export.ErrIDTypeInvalid},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRunner(tc.store, map[export.Type]Source{export.TypeCases: tc.source}, nil, slog.Default())
			r.process(t.Context(), &tc.job)

			if !slices.Equal(tc.source.fetched, tc.wantFetched) {
				t.Fatalf("fetched pages = %v, want %v", tc.source.fetched, tc.wantFetched)
			}

			if tc.store.completed != tc.wantCompleted {
				t.Fatalf("completed = %v, want %v", tc.store.completed, tc.wantCompleted)
			}

			var wantStops []stopCall
			if tc.wantStop != nil {
				wantStops = []stopCall{*tc.wantStop}
			}

			if !slices.Equal(tc.store.stops, wantStops) {
				t.Fatalf("stops = %+v, want %+v", tc.store.stops, wantStops)
			}
		})
	}
}

type fakeAuth struct {
	authclient.AuthClient

	errs map[string]error
}

func (f *fakeAuth) UserInfo(ctx context.Context, _ *authmodel.UserinfoRequest, _ ...grpc.CallOption) (*authmodel.Userinfo, error) {
	md, _ := metadata.FromOutgoingContext(ctx)

	return &authmodel.Userinfo{}, f.errs[md.Get(exportAccessHeader)[0]]
}

func TestRunnerCancelLoggedOut(t *testing.T) {
	s := &fakeStore{tokens: []export.PausedToken{
		{JobID: 1, Token: "active"},
		{JobID: 2, Token: "revoked"},
		{JobID: 3, Token: "auth-down"},
	}}
	auth := &fakeAuth{errs: map[string]error{
		"revoked":   status.Error(codes.Unauthenticated, "invalid access token"),
		"auth-down": status.Error(codes.Unavailable, "no connection"),
	}}

	NewRunner(s, nil, auth, slog.Default()).cancelLoggedOut(t.Context())

	if !slices.Equal(s.canceled, []int64{2}) {
		t.Fatalf("canceled = %v, want [2]", s.canceled)
	}
}
