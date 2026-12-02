package seed

import (
	"context"
	"fmt"
	"strings"

	"github.com/emoss08/keel"
)

// newTenantsKey prefixes the keel_meta key that marks a PerTenant seed as not yet applied to
// tenants a CreatesTenants seed created: "new_tenants/<seed>". Its value is the token of the run
// and creation that wrote it, so a PerTenant seed's run clears only the mark it covered.
const newTenantsKey = "new_tenants/"

const (
	// upsertNewTenants marks the seeds $1 with the token $2.
	upsertNewTenants = `INSERT INTO keel_meta (key, value) SELECT $3 || n, $2 FROM unnest($1::text[]) AS n
    ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`
	// deleteNewTenants clears the mark $1 when it still holds the token $2.
	deleteNewTenants = `DELETE FROM keel_meta WHERE key = $1 AND value = $2`
	// deleteNewTenantsOf clears the marks of the seeds $1, for Prune.
	deleteNewTenantsOf = `DELETE FROM keel_meta WHERE key = ANY(SELECT $2 || n FROM unnest($1::text[]) AS n)`
)

// markNewTenants marks every seed of names, in the transaction on ctx, as owing the tenants a
// seed created, with token.
func markNewTenants(ctx context.Context, db *keel.DB, names []string, token string) error {
	if _, err := keel.Exec(ctx, db, upsertNewTenants, names, token, newTenantsKey); err != nil {
		return fmt.Errorf("mark the new tenants pending: %w", err)
	}
	return nil
}

// clearNewTenants clears seed's mark, in the transaction on ctx, when it still holds token: a mark
// a later creation wrote stays. An empty token clears nothing.
func clearNewTenants(ctx context.Context, db *keel.DB, seed, token string) error {
	if token == "" {
		return nil
	}
	if _, err := keel.Exec(ctx, db, deleteNewTenants, newTenantsKey+seed, token); err != nil {
		return fmt.Errorf("clear the new tenants mark: %w", err)
	}
	return nil
}

// newTenantsSeed returns the seed a keel_meta key marks, and whether it is such a mark.
func newTenantsSeed(key string) (string, bool) { return strings.CutPrefix(key, newTenantsKey) }
