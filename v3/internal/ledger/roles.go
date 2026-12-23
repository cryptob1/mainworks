package ledger

import (
	"context"
	"errors"
	"maps"

	"github.com/jackc/pgx/v5"
)

// Build and Review are the only roles an operator can switch in Factory
// Settings. Tests and QA stay with the trusted runners.
const (
	RoleBuild  = "build"
	RoleReview = "review"
)

var (
	ErrStaleRoles      = errors.New("role settings changed since they were read")
	ErrUnsupportedRole = errors.New("only Build and Review can be switched")
)

// RoleSettings is the latest operator choice per alias and role. Off holds
// the switched-off pairs keyed by RoleKey. Revision is the newest history
// row for this project, zero before any change.
type RoleSettings struct {
	Revision int64
	Off      map[string]bool
}

// RoleKey names one alias and role in RoleSettings.Off.
func RoleKey(alias, role string) string { return alias + "/" + role }

// Roles reads the current switches in one consistent snapshot.
func (s *Store) Roles(ctx context.Context) (RoleSettings, error) {
	var r RoleSettings
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		r, err = s.readRoles(ctx, tx)
		return err
	})
	return r, err
}

func (s *Store) readRoles(ctx context.Context, tx pgx.Tx) (RoleSettings, error) {
	r := RoleSettings{Off: map[string]bool{}}
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(id),0) FROM mw3_role_settings WHERE project=$1", s.project).Scan(&r.Revision); err != nil {
		return r, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (alias,role) alias,role,enabled FROM mw3_role_settings
 WHERE project=$1 ORDER BY alias,role,id DESC`, s.project)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias, role string
		var enabled bool
		if err := rows.Scan(&alias, &role, &enabled); err != nil {
			return r, err
		}
		if !enabled {
			r.Off[RoleKey(alias, role)] = true
		}
	}
	return r, rows.Err()
}

// SetRole switches one alias's Build or Review role for future dispatches.
// It takes the dispatch lock, refuses a revision other than the one the
// caller read, lets check refuse the result, records one history row with
// the database user and time, and returns the settings read back in the
// same transaction. Assignments in progress keep their leases.
func (s *Store) SetRole(ctx context.Context, alias, role string, enabled bool, revision int64, note string, check func(current, next RoleSettings) error) (RoleSettings, error) {
	if role != RoleBuild && role != RoleReview {
		return RoleSettings{}, ErrUnsupportedRole
	}
	var out RoleSettings
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.lockDispatch(ctx, tx); err != nil {
			return err
		}
		current, err := s.readRoles(ctx, tx)
		if err != nil {
			return err
		}
		if current.Revision != revision {
			return ErrStaleRoles
		}
		next := RoleSettings{Revision: current.Revision, Off: maps.Clone(current.Off)}
		if enabled {
			delete(next.Off, RoleKey(alias, role))
		} else {
			next.Off[RoleKey(alias, role)] = true
		}
		if check != nil {
			if err = check(current, next); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, "INSERT INTO mw3_role_settings(project,alias,role,enabled,note) VALUES($1,$2,$3,$4,$5)", s.project, alias, role, enabled, note); err != nil {
			return err
		}
		if err = s.changed(ctx, tx); err != nil {
			return err
		}
		out, err = s.readRoles(ctx, tx)
		return err
	})
	return out, err
}

// roleOff reports whether the alias reserved for an assignment in stage
// building or review is switched off. claim calls it under the dispatch lock.
func (s *Store) roleOff(ctx context.Context, tx pgx.Tx, alias, stage string) (bool, error) {
	role := RoleBuild
	if stage == "review" {
		role = RoleReview
	}
	var off bool
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT NOT enabled FROM mw3_role_settings
 WHERE project=$1 AND alias=$2 AND role=$3 ORDER BY id DESC LIMIT 1),false)`, s.project, alias, role).Scan(&off)
	return off, err
}
