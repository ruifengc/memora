package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type MemoryRevision struct {
	Version    string    `json:"version"`
	Title      string    `json:"title,omitempty"`
	Text       string    `json:"text"`
	Source     string    `json:"source,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
	ReplacedAt time.Time `json:"replaced_at"`
}

type RevisionLink struct {
	Version    string    `json:"version"`
	Title      string    `json:"title,omitempty"`
	Excerpt    string    `json:"excerpt"`
	Path       string    `json:"path"`
	UpdatedAt  time.Time `json:"updated_at"`
	ReplacedAt time.Time `json:"replaced_at"`
}

type RevisionPage struct {
	Items []RevisionLink `json:"items"`
	Next  int64          `json:"next,omitempty"`
}

func (s *Store) Revision(ctx context.Context, ref Ref, version string) (MemoryRevision, error) {
	if !ValidRef(ref) || !slug.MatchString(version) {
		return MemoryRevision{}, ErrInvalid
	}
	var out MemoryRevision
	var updated, replaced int64
	err := s.db.QueryRowContext(ctx, `SELECT r.version,r.title,r.text,r.source,r.updated_at,r.replaced_at
		FROM memory_revisions r JOIN memories m ON m.id=r.memory_id
		WHERE m.project=? AND m.key=? AND r.version=?`, ref.Project, ref.Key, version).
		Scan(&out.Version, &out.Title, &out.Text, &out.Source, &updated, &replaced)
	if errors.Is(err, sql.ErrNoRows) {
		return MemoryRevision{}, ErrNotFound
	}
	out.UpdatedAt, out.ReplacedAt = time.UnixMilli(updated).UTC(), time.UnixMilli(replaced).UTC()
	return out, err
}

func (s *Store) Revisions(ctx context.Context, ref Ref, after int64) (RevisionPage, error) {
	if after < 0 {
		return RevisionPage{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RevisionPage{}, err
	}
	defer tx.Rollback()
	id, err := memoryID(ctx, tx, ref)
	if err != nil {
		return RevisionPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,version,title,substr(text,1,241),updated_at,replaced_at
		FROM memory_revisions WHERE memory_id=? AND id>? ORDER BY id LIMIT 21`, id, after)
	if err != nil {
		return RevisionPage{}, err
	}
	defer rows.Close()
	out := RevisionPage{Items: []RevisionLink{}}
	var last int64
	for rows.Next() {
		var rowID, updated, replaced int64
		var item RevisionLink
		if err := rows.Scan(&rowID, &item.Version, &item.Title, &item.Excerpt, &updated, &replaced); err != nil {
			return RevisionPage{}, err
		}
		if len(out.Items) == 20 {
			out.Next = last
			break
		}
		item.Excerpt = excerpt(item.Excerpt, nil)
		item.Path = memoryPath(ref) + "/revisions/" + item.Version
		item.UpdatedAt, item.ReplacedAt = time.UnixMilli(updated).UTC(), time.UnixMilli(replaced).UTC()
		out.Items = append(out.Items, item)
		last = rowID
	}
	if err := rows.Err(); err != nil {
		return RevisionPage{}, err
	}
	if err := rows.Close(); err != nil {
		return RevisionPage{}, err
	}
	return out, tx.Commit()
}
