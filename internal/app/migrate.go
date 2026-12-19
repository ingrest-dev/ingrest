package app

import (
	"context"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/migrate"
	"github.com/ingrest-dev/ingrest/internal/postgres"
)

func (a *App) importStage() (*migrate.Staged, error) {
	st, err := a.Backups.ImportStage()
	if err != nil {
		return nil, err
	}
	return &migrate.Staged{ID: st.ID, Report: st.Report, Config: st.Config, Key: st.Key, Open: st.Open, ReadFile: st.ReadFile, Close: st.Close}, nil
}

type migrateKeys struct{ b *backups.Service }

func (k migrateKeys) Open(keys, access string) (migrate.DataSource, error) {
	return k.b.OpenForeignKeys(keys, access)
}

func (k migrateKeys) Hold(ctx context.Context, src migrate.DataSource, submit func(string) (*jobs.Job, error)) (string, error) {
	return k.b.SubmitWithKeys(ctx, src.(*backups.ForeignKeys), submit)
}

func (k migrateKeys) Take(request string) (migrate.DataSource, error) {
	return k.b.TakeForeignKeys(request)
}

func (a *App) migratePG(ctx context.Context, log backups.Logger, name string, major int) (*postgres.PgInstance, error) {
	return a.PG.CreateNow(ctx, log, postgres.PgCreateInput{Name: name, Major: major}, a.Jobs.Hold)
}
