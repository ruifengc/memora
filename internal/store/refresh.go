package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

func queue(ctx context.Context, tx *sql.Tx, ref Ref, deleted bool, now int64) error {
	var generation int64
	err := tx.QueryRowContext(ctx, `INSERT INTO refresh(project,generation,due) VALUES (?,1,?)
		ON CONFLICT(project) DO UPDATE SET generation=generation+1,
			due=CASE WHEN generation>published THEN min(due,excluded.due) ELSE excluded.due END,
			failures=0 RETURNING generation`, ref.Project, now+500).Scan(&generation)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO pending_memories(project,key,generation,deleted) VALUES (?,?,?,?)
		ON CONFLICT(project,key) DO UPDATE SET generation=excluded.generation,deleted=excluded.deleted`,
		ref.Project, ref.Key, generation, deleted)
	return err
}

type Change struct {
	Key     string `json:"key"`
	Deleted bool   `json:"deleted,omitempty"`
	Title   string `json:"title,omitempty"`
	Text    string `json:"text,omitempty"`
}

type Refresh struct {
	Project           string
	Generation        int64
	Failures          int
	BaseVersion       string
	MayRewriteContext bool
	Current           *Context
	Changes           []Change
	Supporting        []Change
	Topics            []TopicLink
}

type Revision struct {
	Context *WriteContext
	Topics  []TopicEdit
}

// NextRefresh reads a bounded batch of actual edits, the current overview,
// and a few existing entries that support the overview or touched topics.
func (s *Store) NextRefresh(ctx context.Context) (Refresh, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Refresh{}, err
	}
	defer tx.Rollback()
	var work Refresh
	var manual int64
	err = tx.QueryRowContext(ctx, `SELECT project,generation,failures,manual_generation FROM refresh
		WHERE generation>published AND due<=? ORDER BY due,project LIMIT 1`, time.Now().UnixMilli()).
		Scan(&work.Project, &work.Generation, &work.Failures, &manual)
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
	work.Topics, err = listTopics(ctx, tx, work.Project, 32)
	if err != nil {
		return Refresh{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.key,p.deleted,coalesce(m.title,''),coalesce(substr(m.text,1,900),''),
		p.generation FROM pending_memories p LEFT JOIN active_memories m ON m.project=p.project AND m.key=p.key
		WHERE p.project=? ORDER BY p.generation,p.key LIMIT 12`, work.Project)
	if err != nil {
		return Refresh{}, err
	}
	keys := []string{}
	defer rows.Close()
	for rows.Next() {
		var change Change
		var generation int64
		if err := rows.Scan(&change.Key, &change.Deleted, &change.Title, &change.Text, &generation); err != nil {
			return Refresh{}, err
		}
		work.Changes = append(work.Changes, change)
		keys = append(keys, change.Key)
		work.MayRewriteContext = work.MayRewriteContext || generation > manual
	}
	if err := rows.Err(); err != nil {
		return Refresh{}, err
	}
	keyJSON, _ := json.Marshal(keys)
	work.Supporting, err = supportingMemories(ctx, tx, work.Project, string(keyJSON))
	if err != nil {
		return Refresh{}, err
	}
	return work, tx.Commit()
}

func supportingMemories(ctx context.Context, tx *sql.Tx, project, keys string) ([]Change, error) {
	rows, err := tx.QueryContext(ctx, `
		WITH changed AS (
			SELECT id FROM active_memories WHERE project=? AND key IN (SELECT value FROM json_each(?))
		), related AS (
			SELECT memory_id FROM context_refs WHERE scope=?
			UNION
			SELECT tm.memory_id FROM topic_members tm WHERE tm.topic_id IN (
				SELECT topic_id FROM topic_members WHERE memory_id IN (SELECT id FROM changed)
			)
		)
		SELECT m.key,m.title,substr(m.text,1,720) FROM related r JOIN active_memories m ON m.id=r.memory_id
		WHERE m.id NOT IN (SELECT id FROM changed)
		ORDER BY EXISTS(SELECT 1 FROM context_refs cr WHERE cr.memory_id=m.id) DESC,m.updated_at DESC,m.id DESC
		LIMIT 12`, project, keys, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Change{}
	for rows.Next() {
		var item Change
		if err := rows.Scan(&item.Key, &item.Title, &item.Text); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) FinishRefresh(ctx context.Context, job Refresh, revision Revision) error {
	if revision.Context != nil {
		if !job.MayRewriteContext {
			return ErrConflict
		}
		if err := validateContext(job.Project, *revision.Context); err != nil {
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
		AND generation=? AND published<generation)`, job.Project, job.Generation).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrConflict
	}
	_, current, err := readContext(ctx, tx, job.Project)
	if err != nil {
		return err
	}
	if current != job.BaseVersion {
		return ErrConflict
	}
	for _, edit := range revision.Topics {
		if err := writeTopic(ctx, tx, Ref{Project: job.Project, Key: edit.Key}, edit.WriteTopic, false); err != nil {
			return err
		}
	}
	if revision.Context != nil {
		if _, err := putContext(ctx, tx, job.Project, *revision.Context); err != nil {
			return err
		}
	}
	for _, change := range job.Changes {
		result, err := tx.ExecContext(ctx, "DELETE FROM pending_memories WHERE project=? AND key=?", job.Project, change.Key)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			// A concurrent worker already processed this batch.
			return ErrConflict
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE refresh SET failures=0,due=?,
		published=CASE WHEN EXISTS(SELECT 1 FROM pending_memories WHERE project=refresh.project)
			THEN published ELSE generation END WHERE project=?`, time.Now().UnixMilli(), job.Project)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DelayRefresh(ctx context.Context, job Refresh) error {
	delay := min(5*time.Minute, time.Second*(1<<min(job.Failures+1, 9)))
	_, err := s.db.ExecContext(ctx, `UPDATE refresh SET due=?,failures=failures+1
		WHERE project=? AND generation=? AND published<generation`,
		time.Now().Add(delay).UnixMilli(), job.Project, job.Generation)
	return err
}
