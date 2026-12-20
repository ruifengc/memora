package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// Relation is directed from the memory whose relation set is being edited.
type Relation struct {
	Type   string `json:"type"`
	Target Ref    `json:"target"`
}

type RelationSet struct {
	Items   []Relation `json:"items"`
	Version string     `json:"version"`
}

type RelatedMemory struct {
	Type      string `json:"type"`
	Direction string `json:"direction"`
	Memory    Hit    `json:"memory"`
	Path      string `json:"path"`
}

type RelatedPage struct {
	Items []RelatedMemory `json:"items"`
	Next  int64           `json:"next,omitempty"`
}

func memoryID(ctx context.Context, tx *sql.Tx, ref Ref) (int64, error) {
	if !ValidRef(ref) {
		return 0, ErrInvalid
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM memories WHERE project=? AND key=?`, ref.Project, ref.Key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

func relationVersion(items []Relation) string {
	data, _ := json.Marshal(items)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:16])
}

func readRelations(ctx context.Context, tx *sql.Tx, id int64) (RelationSet, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.kind,m.project,m.key FROM memory_relations r
		JOIN memories m ON m.id=r.target_id WHERE r.source_id=? ORDER BY m.project,m.key,r.kind`, id)
	if err != nil {
		return RelationSet{}, err
	}
	defer rows.Close()
	out := RelationSet{Items: []Relation{}}
	for rows.Next() {
		var item Relation
		if err := rows.Scan(&item.Type, &item.Target.Project, &item.Target.Key); err != nil {
			return RelationSet{}, err
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return RelationSet{}, err
	}
	out.Version = relationVersion(out.Items)
	return out, nil
}

func (s *Store) Relations(ctx context.Context, ref Ref) (RelationSet, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RelationSet{}, err
	}
	defer tx.Rollback()
	id, err := memoryID(ctx, tx, ref)
	if err != nil {
		return RelationSet{}, err
	}
	out, err := readRelations(ctx, tx, id)
	if err != nil {
		return RelationSet{}, err
	}
	return out, tx.Commit()
}

func (s *Store) PutRelations(ctx context.Context, ref Ref, items []Relation, condition Condition) (RelationSet, error) {
	if !ValidRef(ref) || len(items) > 64 {
		return RelationSet{}, ErrInvalid
	}
	seen := make(map[Relation]bool, len(items))
	for _, item := range items {
		if !ValidRef(item.Target) || item.Target == ref || !slug.MatchString(item.Type) || len(item.Type) > 64 || seen[item] {
			return RelationSet{}, fmt.Errorf("%w: invalid or duplicate relation", ErrInvalid)
		}
		seen[item] = true
	}
	items = append([]Relation{}, items...)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Target.Project != items[j].Target.Project {
			return items[i].Target.Project < items[j].Target.Project
		}
		if items[i].Target.Key != items[j].Target.Key {
			return items[i].Target.Key < items[j].Target.Key
		}
		return items[i].Type < items[j].Type
	})
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RelationSet{}, err
	}
	defer tx.Rollback()
	id, err := memoryID(ctx, tx, ref)
	if err != nil {
		return RelationSet{}, err
	}
	current, err := readRelations(ctx, tx, id)
	if err != nil {
		return RelationSet{}, err
	}
	// The empty set is still an existing representation for an existing memory.
	if condition.CreateOnly {
		return RelationSet{}, ErrConflict
	}
	condition.CreateOnly = false
	if err := compare(current.Version, condition); err != nil {
		return RelationSet{}, err
	}
	if relationVersion(items) != current.Version {
		// Validate every target before changing the set.
		targets := make([]int64, len(items))
		for i, item := range items {
			targets[i], err = memoryID(ctx, tx, item.Target)
			if errors.Is(err, ErrNotFound) {
				return RelationSet{}, fmt.Errorf("%w: relation target does not exist", ErrInvalid)
			}
			if err != nil {
				return RelationSet{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM memory_relations WHERE source_id=?`, id); err != nil {
			return RelationSet{}, err
		}
		for i, item := range items {
			if _, err := tx.ExecContext(ctx, `INSERT INTO memory_relations(source_id,target_id,kind) VALUES(?,?,?)`, id, targets[i], item.Type); err != nil {
				return RelationSet{}, err
			}
		}
	}
	out := RelationSet{Items: items, Version: relationVersion(items)}
	return out, tx.Commit()
}

func memoryPath(ref Ref) string {
	if ref.Project == "" {
		return "/v1/memories/" + ref.Key
	}
	return "/v1/projects/" + ref.Project + "/memories/" + ref.Key
}

// Related returns both outgoing and incoming edges, one bounded hop at a time.
func (s *Store) Related(ctx context.Context, ref Ref, after int64) (RelatedPage, error) {
	if after < 0 {
		return RelatedPage{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RelatedPage{}, err
	}
	defer tx.Rollback()
	id, err := memoryID(ctx, tx, ref)
	if err != nil {
		return RelatedPage{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.kind,r.source_id=?,m.project,m.key,m.title,
		substr(m.text,1,241),m.source,m.original IS NOT NULL OR EXISTS
			(SELECT 1 FROM observations o WHERE o.memory_id=m.id AND o.original IS NOT NULL)
		FROM memory_relations r JOIN memories m ON m.id=CASE WHEN r.source_id=? THEN r.target_id ELSE r.source_id END
		WHERE (r.source_id=? OR r.target_id=?) AND r.id>? ORDER BY r.id LIMIT 21`, id, id, id, id, after)
	if err != nil {
		return RelatedPage{}, err
	}
	defer rows.Close()
	out := RelatedPage{Items: []RelatedMemory{}}
	var last int64
	for rows.Next() {
		var rowID int64
		var outgoing bool
		var item RelatedMemory
		if err := rows.Scan(&rowID, &item.Type, &outgoing, &item.Memory.Project, &item.Memory.Key,
			&item.Memory.Title, &item.Memory.Excerpt, &item.Memory.Source, &item.Memory.HasOriginal); err != nil {
			return RelatedPage{}, err
		}
		if len(out.Items) == 20 {
			out.Next = last
			break
		}
		item.Direction = "incoming"
		if outgoing {
			item.Direction = "outgoing"
		}
		item.Path = memoryPath(item.Memory.Ref)
		item.Memory.Excerpt = excerpt(item.Memory.Excerpt, nil)
		out.Items = append(out.Items, item)
		last = rowID
	}
	if err := rows.Err(); err != nil {
		return RelatedPage{}, err
	}
	if err := rows.Close(); err != nil {
		return RelatedPage{}, err
	}
	return out, tx.Commit()
}
