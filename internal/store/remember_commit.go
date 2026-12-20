package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

func allowedRememberProject(draft RememberDraft, project string) bool {
	if !ValidProject(project) {
		return false
	}
	if draft.Input.Project != nil {
		return project == *draft.Input.Project
	}
	if project == "" {
		return true
	}
	for _, item := range draft.Projects {
		if item.Key == project {
			return true
		}
	}
	for _, item := range draft.Candidates {
		if item.Project == project {
			return true
		}
	}
	return false
}

// CommitRemember checks the entire candidate snapshot and records the source
// with the memory in the same transaction. The model cannot mutate any other key.
func (s *Store) CommitRemember(ctx context.Context, input RememberInput, draft RememberDraft, decision RememberDecision) (RememberResult, error) {
	if err := validateRemember(input); err != nil {
		return RememberResult{}, err
	}
	if rememberFingerprint(input) != draft.Fingerprint || input.ID != draft.Input.ID || len(decision.Relations) > 8 {
		return RememberResult{}, ErrInvalid
	}
	if decision.Action != "skip" && decision.Action != "create" && decision.Action != "update" && decision.Action != "keep" {
		return RememberResult{}, ErrInvalid
	}
	if decision.Action == "create" && !allowedRememberProject(draft, decision.Project) ||
		(decision.Action == "update" || decision.Action == "keep") && (decision.Target == nil || !candidateInDraft(draft, *decision.Target) ||
			input.Project != nil && decision.Target.Project != *input.Project) ||
		decision.Action == "skip" && len(decision.Relations) != 0 {
		return RememberResult{}, ErrInvalid
	}
	if (decision.Action == "create" || decision.Action == "update") &&
		(strings.TrimSpace(decision.Text) == "" || !validText(decision.Text, MemoryBytes) || !validText(decision.Title, 512)) {
		return RememberResult{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RememberResult{}, err
	}
	defer tx.Rollback()
	previous, err := readRememberResult(ctx, tx, input.ID, draft.Fingerprint)
	if err != nil {
		return RememberResult{}, err
	}
	if previous != nil {
		return *previous, nil
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM memory_clock WHERE id=1`).Scan(&revision); err != nil {
		return RememberResult{}, err
	}
	if revision != draft.Revision {
		return RememberResult{}, ErrConflict
	}
	var ref Ref
	var memoryIDValue any
	action := map[string]string{"create": "created", "update": "updated", "keep": "kept", "skip": "skipped"}[decision.Action]
	if decision.Action == "create" {
		// Receipts govern retries. A deleted receipt frees its ID even if the memory survives.
		key, errKey := NewRememberID()
		if errKey != nil {
			return RememberResult{}, errKey
		}
		ref = Ref{Project: decision.Project, Key: "m-" + key}
		_, err = putMemory(ctx, tx, ref, WriteMemory{Title: decision.Title, Text: decision.Text, Source: input.Source}, Condition{CreateOnly: true})
	} else if decision.Action == "update" || decision.Action == "keep" {
		ref = *decision.Target
		if decision.Action == "update" {
			var source string
			var original sql.NullString
			err = tx.QueryRowContext(ctx, `SELECT source,original FROM memories WHERE project=? AND key=?`, ref.Project, ref.Key).Scan(&source, &original)
			var raw *string
			if original.Valid {
				raw = &original.String
			}
			if err == nil {
				_, err = putMemory(ctx, tx, ref, WriteMemory{Title: decision.Title, Text: decision.Text, Source: source, Original: raw}, Condition{Match: "*"})
			}
		}
	}
	if err != nil {
		return RememberResult{}, err
	}
	if decision.Action != "skip" {
		id, err := memoryID(ctx, tx, ref)
		if err != nil {
			return RememberResult{}, err
		}
		memoryIDValue = id
		for _, relation := range decision.Relations {
			if !candidateInDraft(draft, relation.Target) || relation.Target == ref || !slug.MatchString(relation.Type) || len(relation.Type) > 64 {
				return RememberResult{}, ErrInvalid
			}
			target, err := memoryID(ctx, tx, relation.Target)
			if err != nil {
				return RememberResult{}, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO memory_relations(source_id,target_id,kind) VALUES(?,?,?) ON CONFLICT DO NOTHING`, id, target, relation.Type); err != nil {
				return RememberResult{}, err
			}
		}
	}
	beforeOriginal := false
	if memoryIDValue != nil {
		if err := tx.QueryRowContext(ctx, `SELECT m.original IS NOT NULL OR EXISTS
			(SELECT 1 FROM observations o WHERE o.memory_id=m.id AND o.original IS NOT NULL) FROM memories m WHERE m.id=?`, memoryIDValue).Scan(&beforeOriginal); err != nil {
			return RememberResult{}, err
		}
	}
	now := time.Now().UnixMilli()
	storedText := input.Text
	if decision.Action == "skip" {
		// Keep an idempotency receipt and any explicitly supplied original,
		// without accumulating text the model judged non-durable.
		storedText = ""
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO observations(id,fingerprint,agent,session,source,text,original,occurred_at,action,memory_id,project,memory_key,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, input.ID, draft.Fingerprint, input.Agent, input.Session, input.Source,
		storedText, input.Original, input.OccurredAt, action, memoryIDValue, ref.Project, ref.Key, now)
	if err != nil {
		return RememberResult{}, err
	}
	if decision.Action == "keep" && input.Original != nil && !beforeOriginal {
		if _, err := tx.ExecContext(ctx, `UPDATE memories SET version=lower(hex(randomblob(16))),updated_at=? WHERE id=?`, now, memoryIDValue); err != nil {
			return RememberResult{}, err
		}
		if err := touchTopics(ctx, tx, ref); err != nil {
			return RememberResult{}, err
		}
	}
	result := RememberResult{ID: input.ID, Action: action}
	if memoryIDValue != nil {
		memory, err := getMemory(ctx, tx, ref)
		if err != nil {
			return RememberResult{}, err
		}
		result.Memory = &memory
	}
	return result, tx.Commit()
}
