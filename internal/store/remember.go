package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// RememberInput is supplied by the integration; original is never sent to the model.
type RememberInput struct {
	ID         string  `json:"id,omitempty"`
	Agent      string  `json:"agent,omitempty"`
	Session    string  `json:"session,omitempty"`
	Project    *string `json:"project,omitempty"`
	Title      string  `json:"title,omitempty"`
	Text       string  `json:"text"`
	Source     string  `json:"source,omitempty"`
	OccurredAt string  `json:"occurred_at,omitempty"`
	Original   *string `json:"original,omitempty"`
	Candidates []Ref   `json:"candidates,omitempty"`
}

type RememberCandidate struct {
	Ref
	Title   string `json:"title,omitempty"`
	Excerpt string `json:"excerpt"`
	Version string `json:"version"`
}

type RememberDraft struct {
	Input          RememberInput       `json:"input"`
	Projects       []ProjectLink       `json:"projects,omitempty"`
	MoreProjects   bool                `json:"more_projects,omitempty"`
	ProjectNext    string              `json:"project_next,omitempty"`
	Topics         []TopicLink         `json:"topics,omitempty"`
	TopicNext      map[string]string   `json:"topic_next,omitempty"`
	Browsed        []string            `json:"browsed,omitempty"`
	Candidates     []RememberCandidate `json:"candidates"`
	MoreCandidates bool                `json:"more_candidates,omitempty"`
	Revision       int64               `json:"-"`
	Fingerprint    string              `json:"-"`
}

type RememberDecision struct {
	Action    string     `json:"action"`
	Project   string     `json:"project,omitempty"`
	Topic     string     `json:"topic,omitempty"`
	After     string     `json:"after,omitempty"`
	Target    *Ref       `json:"target,omitempty"`
	Title     string     `json:"title,omitempty"`
	Text      string     `json:"text,omitempty"`
	Relations []Relation `json:"relations,omitempty"`
}

type RememberResult struct {
	ID     string  `json:"id"`
	Action string  `json:"action"`
	Memory *Memory `json:"memory,omitempty"`
}

func NewRememberID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(data[:]), nil
}

func validateRemember(input RememberInput) error {
	if !slug.MatchString(input.ID) || strings.TrimSpace(input.Text) == "" || !validText(input.Text, 12000) ||
		!validText(input.Title, 512) || !validText(input.Source, 2048) || !validText(input.Agent, 128) ||
		!validText(input.Session, 256) || input.Project != nil && !ValidProject(*input.Project) || len(input.Candidates) > 8 {
		return fmt.Errorf("%w: invalid memory input", ErrInvalid)
	}
	if input.Original != nil && !validText(*input.Original, OriginalBytes) {
		return fmt.Errorf("%w: invalid original", ErrInvalid)
	}
	if input.OccurredAt != "" {
		if _, err := time.Parse(time.RFC3339, input.OccurredAt); err != nil {
			if _, err := time.Parse("2006-01-02", input.OccurredAt); err != nil {
				return fmt.Errorf("%w: occurred_at must be a date or RFC3339 time", ErrInvalid)
			}
		}
	}
	for _, ref := range input.Candidates {
		if !ValidRef(ref) {
			return fmt.Errorf("%w: invalid candidate", ErrInvalid)
		}
	}
	return nil
}

func rememberFingerprint(input RememberInput) string {
	input.ID = ""
	data, _ := json.Marshal(input)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func clipBytes(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func readRememberResult(ctx context.Context, tx *sql.Tx, id, fingerprint string) (*RememberResult, error) {
	var got, action, project, key string
	err := tx.QueryRowContext(ctx, `SELECT fingerprint,action,project,memory_key FROM observations WHERE id=?`, id).
		Scan(&got, &action, &project, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if got != fingerprint {
		return nil, ErrConflict
	}
	result := &RememberResult{ID: id, Action: action}
	if key != "" {
		memory, err := getMemory(ctx, tx, Ref{Project: project, Key: key})
		if err != nil {
			return nil, err
		}
		result.Memory = &memory
	}
	return result, nil
}

// PrepareRemember reads the catalog and bounded candidates in one snapshot.
func (s *Store) PrepareRemember(ctx context.Context, input RememberInput) (RememberDraft, *RememberResult, error) {
	if err := validateRemember(input); err != nil {
		return RememberDraft{}, nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RememberDraft{}, nil, err
	}
	defer tx.Rollback()
	fingerprint := rememberFingerprint(input)
	previous, err := readRememberResult(ctx, tx, input.ID, fingerprint)
	if err != nil || previous != nil {
		return RememberDraft{}, previous, err
	}
	draft := RememberDraft{Input: input, Fingerprint: fingerprint, Candidates: []RememberCandidate{}}
	// The low-density original is only stored when the decision commits.
	draft.Input.Original = nil
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM memory_clock WHERE id=1`).Scan(&draft.Revision); err != nil {
		return RememberDraft{}, nil, err
	}
	page, err := projectPage(ctx, tx, "", 32)
	if err != nil {
		return RememberDraft{}, nil, err
	}
	draft.Projects, draft.MoreProjects, draft.ProjectNext = page.Items, page.Next != "", page.Next
	if input.Project != nil {
		draft.Topics, err = listTopics(ctx, tx, *input.Project, 32)
		if err != nil {
			return RememberDraft{}, nil, err
		}
	}
	refs := append([]Ref{}, input.Candidates...)
	if input.Agent != "" && input.Session != "" {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT m.project,m.key FROM observations o
			JOIN active_memories m ON m.id=o.memory_id WHERE o.agent=? AND o.session=?
			ORDER BY o.created_at DESC LIMIT 8`, input.Agent, input.Session)
		if err != nil {
			return RememberDraft{}, nil, err
		}
		for rows.Next() {
			var ref Ref
			if err := rows.Scan(&ref.Project, &ref.Key); err != nil {
				rows.Close()
				return RememberDraft{}, nil, err
			}
			refs = append(refs, ref)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return RememberDraft{}, nil, err
		}
	}
	query := clipBytes(strings.TrimSpace(input.Title+" "+input.Text), 512)
	hits, err := search(ctx, tx, nil, query, 12)
	if err != nil {
		return RememberDraft{}, nil, err
	}
	// Topic descriptions can match the user's wording even when individual
	// memories use different words. Supply those indexes as candidates too.
	topics := append([]TopicLink{}, draft.Topics...)
	for _, project := range draft.Projects {
		topics = append(topics, project.Topics...)
	}
	type scoredTopic struct {
		topic TopicLink
		score int
	}
	var scored []scoredTopic
	seenTopics := make(map[Ref]bool)
	terms := searchTerms(query)
	for _, topic := range topics {
		if seenTopics[topic.Ref] {
			continue
		}
		seenTopics[topic.Ref] = true
		text := lowerASCII(topic.Title + " " + topic.Description)
		score := 0
		for _, term := range terms {
			if utf8.RuneCountInString(term) < 3 && !strings.ContainsFunc(term, func(r rune) bool { return r > 127 }) {
				continue
			}
			if strings.Contains(text, term) {
				score += utf8.RuneCountInString(term)
			}
		}
		if score > 0 {
			scored = append(scored, scoredTopic{topic: topic, score: score})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool { return scored[i].score > scored[j].score })
	for _, candidate := range scored[:min(2, len(scored))] {
		topic, err := readTopic(ctx, tx, candidate.topic.Ref, "")
		if err != nil {
			return RememberDraft{}, nil, err
		}
		for _, hit := range topic.Entries[:min(6, len(topic.Entries))] {
			refs = append(refs, hit.Ref)
		}
	}
	for _, hit := range hits {
		refs = append(refs, hit.Ref)
	}
	recent, err := search(ctx, tx, input.Project, "", 5)
	if err != nil {
		return RememberDraft{}, nil, err
	}
	for _, hit := range recent {
		refs = append(refs, hit.Ref)
	}
	seen := make(map[Ref]bool)
	for _, ref := range refs {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if len(draft.Candidates) >= 32 {
			draft.MoreCandidates = true
			continue
		}
		memory, err := getMemory(ctx, tx, ref)
		if err != nil {
			return RememberDraft{}, nil, err
		}
		draft.Candidates = append(draft.Candidates, rememberCandidate(memory))
	}
	return draft, nil, tx.Commit()
}
