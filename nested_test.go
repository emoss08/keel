package keel_test

import (
	"context"
	"errors"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/internal/testmodels/fleet"
	"github.com/emoss08/keel/internal/testmodels/fleet/fleetdb"
	"github.com/jackc/pgx/v5/pgconn"
)

// customerCodes returns the codes of the tenant's customers, in order.
func customerCodes(t *testing.T, ctx context.Context, d *keel.DB) string {
	t.Helper()
	c := fleetdb.Customers
	var out string
	for _, row := range must(c.Query().Order(c.Code.Asc()).Limit(100).List(ctx, d))(t) {
		out += row.Code + " "
	}
	return out
}

func create(ctx context.Context, d *keel.DB, code string) error {
	return fleetdb.Customers.Create(ctx, d, &fleet.Customer{Name: "nested", Code: code})
}

func TestAJoinedWriteThatFailsRollsBackAloneAndLeavesTheTransactionUsable(t *testing.T) {
	d := db(t)
	ctx := newTenant()
	undo := errors.New("undo")
	ran := 0
	ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
		ok(t, create(ctx, d, "A"))
		err := keel.Write(ctx, d, func(ctx context.Context) error {
			keel.AfterCommit(ctx, func(context.Context) { ran += 10 })
			ok(t, create(ctx, d, "B"))
			return undo
		})
		if !errors.Is(err, undo) {
			t.Fatalf("got %v, want the nested Write's own error", err)
		}
		err = keel.Write(ctx, d, func(ctx context.Context) error { return create(ctx, d, "A") })
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			t.Fatalf("got %v, want the duplicate key error", err)
		}
		keel.AfterCommit(ctx, func(context.Context) { ran++ })
		return create(ctx, d, "C")
	}))
	eq(t, customerCodes(t, ctx, d), "A C ")
	eq(t, ran, 1)
}

func TestAJoinedReadThatFailsLeavesTheTransactionUsable(t *testing.T) {
	d := db(t)
	ctx := newTenant()
	ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
		ok(t, create(ctx, d, "A"))
		err := keel.Read(ctx, d, func(ctx context.Context) error {
			_, err := keel.QueryValue[int](ctx, d, "SELECT 1 / 0")
			return err
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			t.Fatalf("got %v, want division by zero", err)
		}
		return create(ctx, d, "B")
	}))
	eq(t, customerCodes(t, ctx, d), "A B ")
}

func TestNestedWritesRollBackLevelByLevel(t *testing.T) {
	d := db(t)
	ctx := newTenant()
	undo := errors.New("undo")
	ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
		ok(t, keel.Write(ctx, d, func(ctx context.Context) error { return create(ctx, d, "A") }))
		err := keel.Write(ctx, d, func(ctx context.Context) error {
			ok(t, create(ctx, d, "B"))
			ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
				ok(t, keel.Write(ctx, d, func(ctx context.Context) error { return create(ctx, d, "C") }))
				return create(ctx, d, "D")
			}))
			if err := keel.Write(ctx, d, func(ctx context.Context) error {
				ok(t, create(ctx, d, "E"))
				return undo
			}); !errors.Is(err, undo) {
				t.Fatalf("got %v", err)
			}
			eq(t, customerCodes(t, ctx, d), "A B C D ")
			return undo
		})
		if !errors.Is(err, undo) {
			t.Fatalf("got %v", err)
		}
		eq(t, customerCodes(t, ctx, d), "A ")
		ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
			return keel.Write(ctx, d, func(ctx context.Context) error { return create(ctx, d, "F") })
		}))
		return nil
	}))
	eq(t, customerCodes(t, ctx, d), "A F ")
}

func TestASucceedingJoinedWriteCostsNoRoundTrip(t *testing.T) {
	rec := &recorder{}
	d := scopedDB(t, rec)
	ctx := newTenant()
	trips := func(nest func(ctx context.Context, fn func(ctx context.Context) error) error) int {
		t.Helper()
		rec.reset()
		ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
			ok(t, nest(ctx, func(context.Context) error { return nil }))
			ok(t, nest(ctx, func(ctx context.Context) error {
				return nest(ctx, func(ctx context.Context) error {
					_, err := keel.Exec(ctx, d, "SELECT 1")
					return err
				})
			}))
			_, err := keel.Exec(ctx, d, "SELECT 2")
			return err
		}))
		return rec.trips()
	}
	inline := trips(func(ctx context.Context, fn func(ctx context.Context) error) error { return fn(ctx) })
	joined := trips(func(ctx context.Context, fn func(ctx context.Context) error) error {
		return keel.Write(ctx, d, fn)
	})
	eq(t, inline, 2)
	eq(t, joined, inline)
	eq(t, trips(func(ctx context.Context, fn func(ctx context.Context) error) error {
		return keel.Savepoint(ctx, d, fn)
	}), inline)

	rec.reset()
	undo := errors.New("undo")
	ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
		_ = keel.Write(ctx, d, func(context.Context) error { return undo })
		_ = keel.Write(ctx, d, func(ctx context.Context) error {
			_, err := keel.Exec(ctx, d, "SELECT 1")
			ok(t, err)
			return undo
		})
		_, err := keel.Exec(ctx, d, "SELECT 2")
		return err
	}))
	eq(t, rec.trips(), 3)
}

func TestACopyInsideAJoinedWriteRollsBackWithIt(t *testing.T) {
	d := db(t)
	ctx := newTenant()
	undo := errors.New("undo")
	copyRows := func(ctx context.Context, code string) error {
		_, err := fleetdb.Customers.Copy(ctx, d, []*fleet.Customer{{Name: "copied", Code: code}})
		return err
	}
	ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
		if err := keel.Write(ctx, d, func(ctx context.Context) error {
			ok(t, copyRows(ctx, "A"))
			return undo
		}); !errors.Is(err, undo) {
			t.Fatalf("got %v", err)
		}
		ok(t, keel.Write(ctx, d, func(ctx context.Context) error { return copyRows(ctx, "B") }))
		if err := keel.Write(ctx, d, func(ctx context.Context) error {
			ok(t, copyRows(ctx, "C"))
			return undo
		}); !errors.Is(err, undo) {
			t.Fatalf("got %v", err)
		}
		return nil
	}))
	eq(t, customerCodes(t, ctx, d), "B ")
}

func TestAJoinedWriteWithSettingsRestoresThemWhenItFails(t *testing.T) {
	d := db(t)
	ctx := newTenant()
	undo := errors.New("undo")
	read := func(ctx context.Context) string {
		return must(keel.QueryValue[string](ctx, d, "SELECT current_setting('work_mem')"))(t)
	}
	ok(t, keel.Write(ctx, d, func(ctx context.Context) error {
		outer := read(ctx)
		err := keel.Write(ctx, d, func(ctx context.Context) error {
			eq(t, read(ctx), "7MB")
			ok(t, create(ctx, d, "A"))
			return undo
		}, keel.Setting("work_mem", "7MB"))
		if !errors.Is(err, undo) {
			t.Fatalf("got %v", err)
		}
		eq(t, read(ctx), outer)
		return nil
	}))
	eq(t, customerCodes(t, ctx, d), "")
}

func TestAJoinedWriteCancelledMidwayFailsTheTransaction(t *testing.T) {
	d := db(t)
	ctx, cancel := context.WithCancel(newTenant())
	defer cancel()
	err := keel.Write(ctx, d, func(ctx context.Context) error {
		ok(t, create(ctx, d, "A"))
		inner := keel.Write(ctx, d, func(ctx context.Context) error {
			ok(t, create(ctx, d, "B"))
			cancel()
			return create(ctx, d, "C")
		})
		if !errors.Is(inner, context.Canceled) {
			t.Fatalf("got %v, want the cancellation", inner)
		}
		return create(ctx, d, "D")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want the cancellation", err)
	}
	eq(t, customerCodes(t, newTenantLike(ctx), d), "")
}

// newTenantLike returns a context of ctx's tenant that is not cancelled.
func newTenantLike(ctx context.Context) context.Context {
	return context.WithValue(context.Background(), tenantKey{}, ctx.Value(tenantKey{}))
}

func TestAJoinedWriteInsideAForeignTransactionRollsBackAlone(t *testing.T) {
	d := db(t)
	ctx := newTenant()
	pooled, err := keel.Pool(d).Acquire(context.Background())
	ok(t, err)
	defer pooled.Release()
	conn := pooled.Conn()
	tx, err := conn.Begin(context.Background())
	ok(t, err)
	jctx, done := keel.JoinTx(ctx, d, conn)
	undo := errors.New("undo")
	ok(t, keel.Write(jctx, d, func(ctx context.Context) error {
		ok(t, create(ctx, d, "A"))
		if err := keel.Write(ctx, d, func(ctx context.Context) error {
			ok(t, create(ctx, d, "B"))
			return undo
		}); !errors.Is(err, undo) {
			t.Fatalf("got %v", err)
		}
		return nil
	}))
	ok(t, tx.Commit(context.Background()))
	done(true)
	eq(t, customerCodes(t, ctx, d), "A ")
}
