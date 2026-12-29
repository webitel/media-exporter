package app

import (
	"context"
	"log/slog"

	authclient "buf.build/gen/go/webitel/webitel-go/grpc/go/_gogrpc"

	"github.com/webitel/media-exporter/internal/domain/model/export"
	"github.com/webitel/media-exporter/internal/exportjob"
)

func (app *App) startExportJobs(ctx context.Context) {
	workers := app.Config.Export.Workers
	if workers <= 0 {
		workers = 4
	}

	exportjob.NewRunner(
		app.Store.Export(),
		map[export.Type]exportjob.Source{export.TypeCases: exportjob.NewCasesSource(app.CasesClient)},
		authclient.NewAuthClient(app.webitelAppConn),
		slog.Default(),
	).Start(ctx, workers)
}
