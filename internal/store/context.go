package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func (s *Store) Startup(ctx context.Context, project string) (StartupContext, error) {
	if !ValidProject(project) {
		return StartupContext{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return StartupContext{}, err
	}
	defer tx.Rollback()
	global, _, err := readContext(ctx, tx, "")
	if err != nil {
		return StartupContext{}, err
	}
	result := StartupContext{Global: global}
	if project != "" {
		result.Project, _, err = readContext(ctx, tx, project)
		if err != nil {
			return StartupContext{}, err
		}
	}
	return result, tx.Commit()
}

func (s *Store) GetContext(ctx context.Context, project string) (Context, error) {
	if !ValidProject(project) {
		return Context{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Context{}, err
	}
	defer tx.Rollback()
	result, _, err := readContext(ctx, tx, project)
	if err != nil {
		return Context{}, err
	}
	if result == nil {
		return Context{}, ErrNotFound
	}
	return *result, tx.Commit()
}

func readContext(ctx context.Context, tx *sql.Tx, scope string) (*Context, string, error) {
	var result Context
	var timestamp int64
	var valid bool
	err := tx.QueryRowContext(ctx, "SELECT project,text,version,updated_at,valid FROM contexts WHERE project=?", scope).
		Scan(&result.Project, &result.Text, &result.Version, &timestamp, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if !valid {
		return nil, result.Version, nil
	}
	result.UpdatedAt = time.UnixMilli(timestamp).UTC()
	rows, err := tx.QueryContext(ctx, `SELECT m.project,m.key FROM context_refs r
		JOIN memories m ON m.id=r.memory_id WHERE r.scope=? ORDER BY m.key`, scope)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var ref Ref
		if err := rows.Scan(&ref.Project, &ref.Key); err != nil {
			return nil, "", err
		}
		result.References = append(result.References, ref)
	}
	return &result, result.Version, rows.Err()
}

func (s *Store) PutContext(ctx context.Context, project string, input WriteContext, condition Condition) (Context, error) {
	if err := validateContext(project, input); err != nil {
		return Context{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Context{}, err
	}
	defer tx.Rollback()
	current, version, err := readContext(ctx, tx, project)
	if err != nil {
		return Context{}, err
	}
	if current == nil {
		version = ""
	}
	if err := compare(version, condition); err != nil {
		return Context{}, err
	}
	result, err := putContext(ctx, tx, project, input)
	if err != nil {
		return Context{}, err
	}
	// An explicit publication supplies the projection for all work queued
	// when it commits. Future memory writes schedule a new refresh.
	if _, err := tx.ExecContext(ctx, "UPDATE refresh SET published=generation,failures=0 WHERE project=?", project); err != nil {
		return Context{}, err
	}
	return result, tx.Commit()
}

func putContext(ctx context.Context, tx *sql.Tx, scope string, input WriteContext) (Context, error) {
	now := time.Now().UnixMilli()
	_, err := tx.ExecContext(ctx, `INSERT INTO contexts(project,text,version,updated_at,valid)
		VALUES (?,?,lower(hex(randomblob(16))),?,1)
		ON CONFLICT(project) DO UPDATE SET text=excluded.text,version=excluded.version,
			updated_at=excluded.updated_at,valid=1`, scope, input.Text, now)
	if err != nil {
		return Context{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM context_refs WHERE scope=?", scope); err != nil {
		return Context{}, err
	}
	for _, ref := range input.References {
		result, err := tx.ExecContext(ctx, `INSERT INTO context_refs(scope,memory_id)
			SELECT ?,id FROM memories WHERE project=? AND key=? ON CONFLICT DO NOTHING`, scope, ref.Project, ref.Key)
		if err != nil {
			return Context{}, err
		}
		if count, err := result.RowsAffected(); err != nil {
			return Context{}, err
		} else if count == 0 {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM memories WHERE project=? AND key=?)", ref.Project, ref.Key).Scan(&exists); err != nil {
				return Context{}, err
			}
			if !exists {
				return Context{}, fmt.Errorf("%w: reference %s does not exist", ErrInvalid, ref.Key)
			}
		}
	}
	result, _, err := readContext(ctx, tx, scope)
	if err != nil {
		return Context{}, err
	}
	return *result, nil
}

func queue(ctx context.Context, tx *sql.Tx, project string, now int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO refresh(project,generation,due) VALUES (?,1,?)
		ON CONFLICT(project) DO UPDATE SET generation=generation+1,due=excluded.due,failures=0`,
		project, now+500)
	return err
}

type Refresh struct {
	Project     string
	Generation  int64
	Failures    int
	BaseVersion string
	Current     *Context
	Recent      []Memory
}

// NextRefresh returns one transactionally consistent view for the worker.
// Pending work stays in SQLite until publication or an explicit refresh result.
func (s *Store) NextRefresh(ctx context.Context) (Refresh, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Refresh{}, err
	}
	defer tx.Rollback()
	var work Refresh
	err = tx.QueryRowContext(ctx, `SELECT project,generation,failures FROM refresh
		WHERE generation>published AND due<=? ORDER BY due,project LIMIT 1`, time.Now().UnixMilli()).
		Scan(&work.Project, &work.Generation, &work.Failures)
	if errors.Is(err, sql.ErrNoRows) {
		return Refresh{}, ErrNotFound
	}
	if err != nil {
		return Refresh{}, err
	}
	work.Current, work.BaseVersion, err = readContext(ctx, tx, work.Project)
	if err != nil {
		return Refresh{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+memoryColumns+
		" FROM memories m WHERE project=? ORDER BY updated_at DESC,id DESC LIMIT 24", work.Project)
	if err != nil {
		return Refresh{}, err
	}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			rows.Close()
			return Refresh{}, err
		}
		work.Recent = append(work.Recent, m)
	}
	if err := rows.Err(); err != nil {
		return Refresh{}, err
	}
	return work, tx.Commit()
}

func (s *Store) FinishRefresh(ctx context.Context, work Refresh, candidate *WriteContext) error {
	if candidate != nil {
		if err := validateContext(work.Project, *candidate); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM refresh WHERE project=?
		AND generation=? AND published<generation)`, work.Project, work.Generation).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrConflict
	}
	_, current, err := readContext(ctx, tx, work.Project)
	if err != nil {
		return err
	}
	if current != work.BaseVersion {
		return ErrConflict
	}
	if candidate != nil {
		if _, err := putContext(ctx, tx, work.Project, *candidate); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE refresh SET published=generation,failures=0 WHERE project=?", work.Project); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DelayRefresh(ctx context.Context, work Refresh) error {
	delay := min(5*time.Minute, time.Second*(1<<min(work.Failures+1, 9)))
	_, err := s.db.ExecContext(ctx, `UPDATE refresh SET due=?,failures=failures+1
		WHERE project=? AND generation=? AND published<generation`,
		time.Now().Add(delay).UnixMilli(), work.Project, work.Generation)
	return err
}
