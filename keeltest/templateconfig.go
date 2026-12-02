package keeltest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/emoss08/keel"
)

// open opens o.Config on the database dsn names: the DSN replaced, the Pool's database too when a
// Pool is set, and no replicas.
func (o TemplateOptions) open(ctx context.Context, dsn string) (*keel.DB, error) {
	cfg := o.Config
	cfg.DSN, cfg.Replicas = dsn, nil
	if cfg.Pool != nil {
		cc, err := pgx.ParseConfig(dsn)
		if err != nil {
			return nil, err
		}
		cfg.Pool = cfg.Pool.Copy()
		cfg.Pool.ConnConfig.Database = cc.Database
	}
	return keel.Open(ctx, cfg)
}
