package store

import (
	"context"
	"database/sql"
	"slices"
)

// MemoryDetails keeps the current note and requested pages in one read snapshot.
type MemoryDetails struct {
	Memory
	Related *RelatedPage     `json:"related,omitempty"`
	Sources *ObservationPage `json:"sources,omitempty"`
	History *RevisionPage    `json:"history,omitempty"`
}

func (s *Store) InspectMemory(ctx context.Context, ref Ref, include []string, after int64) (MemoryDetails, error) {
	var out MemoryDetails
	if !ValidRef(ref) || len(include) == 0 || len(include) > 3 || after < 0 || after != 0 && len(include) != 1 {
		return out, ErrInvalid
	}
	for i, field := range include {
		if slices.Contains(include[:i], field) {
			return MemoryDetails{}, ErrInvalid
		}
		switch field {
		case "related":
			out.Related = &RelatedPage{}
		case "sources":
			out.Sources = &ObservationPage{}
		case "history":
			out.History = &RevisionPage{}
		default:
			return MemoryDetails{}, ErrInvalid
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MemoryDetails{}, err
	}
	defer tx.Rollback()
	id, err := memoryID(ctx, tx, ref)
	if err != nil {
		return MemoryDetails{}, err
	}
	out.Memory, err = getMemory(ctx, tx, ref)
	if err == nil && out.Related != nil {
		*out.Related, err = readRelated(ctx, tx, id, after)
	}
	if err == nil && out.Sources != nil {
		*out.Sources, err = readMemoryObservations(ctx, tx, id, after)
	}
	if err == nil && out.History != nil {
		*out.History, err = readRevisions(ctx, tx, ref, id, after)
	}
	if err != nil {
		return MemoryDetails{}, err
	}
	return out, tx.Commit()
}
