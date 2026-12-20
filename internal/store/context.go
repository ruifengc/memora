package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func (s *Store) Startup(ctx context.Context, project, after string) (StartupContext, error) {
	if !ValidProject(project) || !ValidProject(after) || project != "" && after != "" {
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
	} else {
		projects, err := projectPage(ctx, tx, after, 32)
		if err != nil {
			return StartupContext{}, err
		}
		if len(projects.Items) > 0 {
			result.Projects = projects.Items
			if projects.Next != "" {
				result.Next = "/v1/context?after=" + projects.Next
			}
			result.ProjectCount, err = projectCount(ctx, tx)
			if err != nil {
				return StartupContext{}, err
			}
		}
	}
	scopes := []string{""}
	if project != "" {
		scopes = append(scopes, project)
	}
	for _, scope := range scopes {
		topics, err := listTopics(ctx, tx, scope, 4)
		if err != nil {
			return StartupContext{}, err
		}
		result.Topics = append(result.Topics, topics...)
	}
	result.Markdown = startupMarkdown(result)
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
		JOIN active_memories m ON m.id=r.memory_id WHERE r.scope=? ORDER BY m.key`, scope)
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
	// Earlier changes still get categorized, while their summary changes are
	// covered by this explicit publication.
	if _, err := tx.ExecContext(ctx, "UPDATE refresh SET manual_generation=generation WHERE project=?", project); err != nil {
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
			SELECT ?,id FROM active_memories WHERE project=? AND key=? ON CONFLICT DO NOTHING`, scope, ref.Project, ref.Key)
		if err != nil {
			return Context{}, err
		}
		if count, err := result.RowsAffected(); err != nil {
			return Context{}, err
		} else if count == 0 {
			var exists bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM active_memories WHERE project=? AND key=?)", ref.Project, ref.Key).Scan(&exists); err != nil {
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

func invalidateContext(ctx context.Context, tx *sql.Tx, ref Ref) error {
	_, err := tx.ExecContext(ctx, `UPDATE contexts SET valid=0,version=lower(hex(randomblob(16)))
		WHERE project=? AND valid=1 AND EXISTS (
			SELECT 1 FROM context_refs r JOIN active_memories m ON m.id=r.memory_id
			WHERE r.scope=contexts.project AND m.project=? AND m.key=?
		)`, ref.Project, ref.Project, ref.Key)
	return err
}
