package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/keelcli"
	"github.com/emoss08/keel/project"
)

// stageLoginSQL hands one login to provisionLoginSQL through transaction-local settings, so the
// role names and the verifier are bound values rather than text formatted into SQL.
const stageLoginSQL = "SELECT set_config('keel.login_user', $1, true), " +
	"set_config('keel.login_verifier', $2, true), " +
	"set_config('keel.login_grant', $3, true), " +
	"set_config('keel.login_revoke', $4, true)"

// provisionLoginSQL creates the staged login, or brings an existing role back to a plain login
// with the new verifier: every privilege a login must not have (SUPERUSER, CREATEDB, CREATEROLE,
// REPLICATION, BYPASSRLS) is taken away. It then grants and revokes the staged roles. format's %I
// and %L quote every name and the verifier.
const provisionLoginSQL = `DO $keel_login$
DECLARE
    login text := current_setting('keel.login_user');
    verifier text := current_setting('keel.login_verifier');
    grant_role text := current_setting('keel.login_grant');
    revoke_role text := current_setting('keel.login_revoke');
    existing pg_roles%ROWTYPE;
BEGIN
    SELECT * INTO existing FROM pg_roles WHERE rolname = login;
    IF NOT FOUND THEN
        EXECUTE format(
            'CREATE ROLE %I LOGIN INHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION '
                'NOBYPASSRLS PASSWORD %L',
            login, verifier);
    ELSE
        EXECUTE format('ALTER ROLE %I LOGIN INHERIT %s PASSWORD %L', login, concat_ws(' ',
            CASE WHEN existing.rolsuper THEN 'NOSUPERUSER' END,
            CASE WHEN existing.rolcreatedb THEN 'NOCREATEDB' END,
            CASE WHEN existing.rolcreaterole THEN 'NOCREATEROLE' END,
            CASE WHEN existing.rolreplication THEN 'NOREPLICATION' END,
            CASE WHEN existing.rolbypassrls THEN 'NOBYPASSRLS' END), verifier);
    END IF;
    IF grant_role <> '' THEN
        EXECUTE format('GRANT %I TO %I', grant_role, login);
    END IF;
    IF revoke_role <> '' THEN
        EXECUTE format('REVOKE %I FROM %I', revoke_role, login);
    END IF;
END
$keel_login$`

// loginsCommand is keel logins: it creates or updates the database's login roles.
func loginsCommand(db *project.Database) keelcli.Command {
	return keelcli.Command{
		Name:  "logins",
		Usage: "",
		Summary: "create or update the database's login roles (logins in keel.yaml) with their passwords, " +
			"grants and revokes; run as the migrator with CREATEROLE, safe to run again",
		Run: func(ctx context.Context, env *keelcli.Env, args []string) error {
			fs := env.FlagSet("logins")
			if err := env.Parse(fs, args); err != nil {
				return err
			}
			if fs.NArg() > 0 {
				return keelcli.Usagef("keel: logins takes no arguments")
			}
			logins, err := db.Logins()
			if err != nil {
				return err
			}
			if len(logins) == 0 {
				return keelcli.Usagef("keel: %s has no logins in the project file", db.Name)
			}
			kdb, err := env.DB(ctx)
			if err != nil {
				return err
			}
			if err := provisionLogins(ctx, kdb, logins); err != nil {
				return err
			}
			return writeLogins(env, db.Name, logins)
		},
	}
}

// provisionLogins provisions every login in one transaction: all of them change, or none.
func provisionLogins(ctx context.Context, db *keel.DB, logins []project.Login) error {
	return keel.Write(ctx, db, func(ctx context.Context) error {
		for _, l := range logins {
			verifier, err := scramVerifier(l.Password)
			if err != nil {
				return err
			}
			if _, err := keel.Exec(ctx, db, stageLoginSQL, l.User, verifier, l.Grant, l.Revoke); err != nil {
				return fmt.Errorf("keel: logins: stage %s: %w", l.User, err)
			}
			if _, err := keel.Exec(ctx, db, provisionLoginSQL); err != nil {
				return fmt.Errorf("keel: logins: provision %s: %w", l.User, err)
			}
		}
		return nil
	})
}

// loginDoc is one provisioned login in keel logins -json; it never carries the password.
type loginDoc struct {
	User   string `json:"user"`
	Grant  string `json:"grant,omitempty"`
	Revoke string `json:"revoke,omitempty"`
}

// loginsDoc is keel logins -json's document.
type loginsDoc struct {
	Database string     `json:"database"`
	Logins   []loginDoc `json:"logins"`
}

// writeLogins reports the provisioned logins.
func writeLogins(env *keelcli.Env, database string, logins []project.Login) error {
	if env.JSON() {
		docs := make([]loginDoc, len(logins))
		for i, l := range logins {
			docs[i] = loginDoc{User: l.User, Grant: l.Grant, Revoke: l.Revoke}
		}
		return json.NewEncoder(env.Stdout).Encode(loginsDoc{Database: database, Logins: docs})
	}
	var b strings.Builder
	for _, l := range logins {
		var roles []string
		if l.Grant != "" {
			roles = append(roles, "member of "+l.Grant)
		}
		if l.Revoke != "" {
			roles = append(roles, "not of "+l.Revoke)
		}
		fmt.Fprintf(&b, "Provisioned %s", l.User)
		if len(roles) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(roles, ", "))
		}
		b.WriteString(".\n")
	}
	_, err := io.WriteString(env.Stdout, b.String())
	return err
}
