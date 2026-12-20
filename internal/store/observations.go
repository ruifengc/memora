package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Observation struct {
	ID          string    `json:"id"`
	Agent       string    `json:"agent,omitempty"`
	Session     string    `json:"session,omitempty"`
	Source      string    `json:"source,omitempty"`
	Text        string    `json:"text"`
	OccurredAt  string    `json:"occurred_at,omitempty"`
	Action      string    `json:"action"`
	Memory      *Ref      `json:"memory,omitempty"`
	HasOriginal bool      `json:"has_original"`
	CreatedAt   time.Time `json:"created_at"`
}

type ObservationPage struct {
	Items []ObservationLink `json:"items"`
	Next  int64             `json:"next,omitempty"`
}

type ObservationLink struct {
	ID          string    `json:"id"`
	Agent       string    `json:"agent,omitempty"`
	Session     string    `json:"session,omitempty"`
	Source      string    `json:"source,omitempty"`
	Excerpt     string    `json:"excerpt"`
	OccurredAt  string    `json:"occurred_at,omitempty"`
	Action      string    `json:"action"`
	Path        string    `json:"path"`
	HasOriginal bool      `json:"has_original"`
	CreatedAt   time.Time `json:"created_at"`
}

const observationColumns = `id,agent,session,source,text,occurred_at,action,project,memory_key,original IS NOT NULL,created_at`

func scanObservation(row scanner) (Observation, error) {
	var out Observation
	var project, key string
	var timestamp int64
	err := row.Scan(&out.ID, &out.Agent, &out.Session, &out.Source, &out.Text, &out.OccurredAt,
		&out.Action, &project, &key, &out.HasOriginal, &timestamp)
	if errors.Is(err, sql.ErrNoRows) {
		return Observation{}, ErrNotFound
	}
	if key != "" {
		out.Memory = &Ref{Project: project, Key: key}
	}
	out.CreatedAt = time.UnixMilli(timestamp).UTC()
	return out, err
}

func (s *Store) Observation(ctx context.Context, id string) (Observation, error) {
	if !slug.MatchString(id) {
		return Observation{}, ErrInvalid
	}
	return scanObservation(s.db.QueryRowContext(ctx, `SELECT `+observationColumns+` FROM observations WHERE id=?`, id))
}

func (s *Store) ObservationOriginal(ctx context.Context, id string) (string, error) {
	if !slug.MatchString(id) {
		return "", ErrInvalid
	}
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT original FROM observations WHERE id=? AND original IS NOT NULL`, id).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return text, err
}

func (s *Store) DeleteObservation(ctx context.Context, id string) error {
	if !slug.MatchString(id) {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var memoryIDValue sql.NullInt64
	var hadOriginal bool
	err = tx.QueryRowContext(ctx, `SELECT memory_id,original IS NOT NULL FROM observations WHERE id=?`, id).
		Scan(&memoryIDValue, &hadOriginal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM observations WHERE id=?`, id); err != nil {
		return err
	}
	if memoryIDValue.Valid && hadOriginal {
		var stillHasOriginal bool
		var ref Ref
		if err := tx.QueryRowContext(ctx, `SELECT project,key,original IS NOT NULL OR EXISTS
			(SELECT 1 FROM observations WHERE memory_id=memories.id AND original IS NOT NULL)
			FROM memories WHERE id=?`, memoryIDValue.Int64).Scan(&ref.Project, &ref.Key, &stillHasOriginal); err != nil {
			return err
		}
		if !stillHasOriginal {
			if _, err := tx.ExecContext(ctx, `UPDATE memories SET version=lower(hex(randomblob(16))),updated_at=? WHERE id=?`,
				time.Now().UnixMilli(), memoryIDValue.Int64); err != nil {
				return err
			}
			if err := touchTopics(ctx, tx, ref); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *Store) MemoryObservations(ctx context.Context, ref Ref, after int64) (ObservationPage, error) {
	if after < 0 {
		return ObservationPage{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ObservationPage{}, err
	}
	defer tx.Rollback()
	id, err := memoryID(ctx, tx, ref)
	if err != nil {
		return ObservationPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT rowid,`+observationColumns+` FROM observations WHERE memory_id=? AND rowid>? ORDER BY rowid LIMIT 21`, id, after)
	if err != nil {
		return ObservationPage{}, err
	}
	defer rows.Close()
	out := ObservationPage{Items: []ObservationLink{}}
	var last int64
	for rows.Next() {
		var item Observation
		var rowID, timestamp int64
		var project, key string
		if err := rows.Scan(&rowID, &item.ID, &item.Agent, &item.Session, &item.Source, &item.Text, &item.OccurredAt,
			&item.Action, &project, &key, &item.HasOriginal, &timestamp); err != nil {
			return ObservationPage{}, err
		}
		if len(out.Items) == 20 {
			out.Next = last
			break
		}
		out.Items = append(out.Items, ObservationLink{
			ID: item.ID, Agent: item.Agent, Session: item.Session, Source: item.Source,
			Excerpt: excerpt(item.Text, nil), OccurredAt: item.OccurredAt, Action: item.Action,
			Path: "/v1/observations/" + item.ID, HasOriginal: item.HasOriginal,
			CreatedAt: time.UnixMilli(timestamp).UTC(),
		})
		last = rowID
	}
	if err := rows.Err(); err != nil {
		return ObservationPage{}, err
	}
	if err := rows.Close(); err != nil {
		return ObservationPage{}, err
	}
	return out, tx.Commit()
}
