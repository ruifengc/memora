package store

import (
	"context"
	"database/sql"
)

func rememberCandidate(memory Memory) RememberCandidate {
	return RememberCandidate{Ref: memory.Ref, Title: memory.Title,
		Excerpt: clipBytes(excerpt(memory.Text, nil), 360), Version: memory.Version}
}

func knownRememberProject(draft RememberDraft, project string) bool {
	if !ValidProject(project) {
		return false
	}
	if project == "" || draft.Input.Project != nil && project == *draft.Input.Project {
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

// BrowseRemember exposes the same bounded project and topic routes an agent
// can follow, so the model is not restricted to lexical candidate matches.
func (s *Store) BrowseRemember(ctx context.Context, draft *RememberDraft, project, topic, after string) error {
	if after != "" && topic == "" {
		if after != draft.ProjectNext || !slug.MatchString(after) || project != "" {
			return ErrInvalid
		}
	} else if !knownRememberProject(*draft, project) || topic != "" && !slug.MatchString(topic) || after != "" && !slug.MatchString(after) {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM memory_clock WHERE id=1`).Scan(&revision); err != nil {
		return err
	}
	if revision != draft.Revision {
		return ErrConflict
	}
	if after != "" && topic == "" {
		page, err := projectPage(ctx, tx, after, 32)
		if err != nil {
			return err
		}
		draft.Projects = append(draft.Projects, page.Items...)
		draft.MoreProjects, draft.ProjectNext = page.Next != "", page.Next
		draft.Browsed = append(draft.Browsed, "project catalog after "+after)
		return tx.Commit()
	}
	var refs []Ref
	if topic == "" {
		topics, err := listTopics(ctx, tx, project, 32)
		if err != nil {
			return err
		}
		draft.Topics = append(draft.Topics, topics...)
		mostRecent, err := search(ctx, tx, &project, "", 8)
		if err != nil {
			return err
		}
		for _, hit := range mostRecent {
			refs = append(refs, hit.Ref)
		}
		draft.Browsed = append(draft.Browsed, "project "+project)
	} else {
		value, err := readTopic(ctx, tx, Ref{Project: project, Key: topic}, after)
		if err != nil {
			return err
		}
		for _, hit := range value.Entries {
			refs = append(refs, hit.Ref)
		}
		label := project + "/" + topic
		draft.Browsed = append(draft.Browsed, "topic "+label+" after "+after)
		if value.Next != "" {
			if draft.TopicNext == nil {
				draft.TopicNext = make(map[string]string)
			}
			draft.TopicNext[label] = value.Next
		} else {
			delete(draft.TopicNext, label)
		}
	}
	seen := make(map[Ref]bool, len(draft.Candidates))
	for _, candidate := range draft.Candidates {
		seen[candidate.Ref] = true
	}
	for _, ref := range refs {
		if seen[ref] {
			continue
		}
		if len(draft.Candidates) >= 48 {
			draft.MoreCandidates = true
			continue
		}
		memory, err := getMemory(ctx, tx, ref)
		if err != nil {
			return err
		}
		draft.Candidates = append(draft.Candidates, rememberCandidate(memory))
		seen[ref] = true
	}
	return tx.Commit()
}

func candidateInDraft(draft RememberDraft, ref Ref) bool {
	for _, item := range draft.Candidates {
		if item.Ref == ref {
			return true
		}
	}
	return false
}

func (s *Store) InspectRemember(ctx context.Context, draft RememberDraft, ref Ref) (Memory, error) {
	if !candidateInDraft(draft, ref) {
		return Memory{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM memory_clock WHERE id=1`).Scan(&revision); err != nil {
		return Memory{}, err
	}
	if revision != draft.Revision {
		return Memory{}, ErrConflict
	}
	memory, err := getMemory(ctx, tx, ref)
	if err != nil {
		return Memory{}, err
	}
	return memory, tx.Commit()
}
