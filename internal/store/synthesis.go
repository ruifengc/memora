package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const SynthesisBytes = 2400

type EvidenceRef struct {
	Key     string `json:"key"`
	Version string `json:"version"`
}

type WriteSynthesis struct {
	Text       string        `json:"text"`
	References []EvidenceRef `json:"references"`
}

type TopicSynthesis struct {
	WriteSynthesis
	UpdatedAt time.Time `json:"updated_at"`
}

type TopicEvidence struct {
	EvidenceRef
	Title     string    `json:"title,omitempty"`
	Text      string    `json:"text"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TopicDraft struct {
	Topic    Topic
	Evidence []TopicEvidence
}

// DraftTopic captures the topic version and a bounded set of current notes.
// Their originals never become part of the model input.
func (s *Store) DraftTopic(ctx context.Context, ref Ref, condition Condition) (TopicDraft, error) {
	if !ValidRef(ref) {
		return TopicDraft{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TopicDraft{}, err
	}
	defer tx.Rollback()
	topic, err := readTopic(ctx, tx, ref, "")
	if err != nil {
		return TopicDraft{}, err
	}
	if err := compare(topic.Version, condition); err != nil {
		return TopicDraft{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.key,m.version,m.title,substr(m.text,1,750),m.updated_at
		FROM topics t JOIN topic_members tm ON tm.topic_id=t.id JOIN active_memories m ON m.id=tm.memory_id
		WHERE t.project=? AND t.key=?
		ORDER BY EXISTS (
			SELECT 1 FROM topic_syntheses ts, json_each(ts.evidence) e
			WHERE ts.topic_id=t.id AND m.key=json_extract(e.value,'$.key')
		) DESC,m.updated_at DESC,m.id DESC LIMIT 20`, ref.Project, ref.Key)
	if err != nil {
		return TopicDraft{}, err
	}
	defer rows.Close()
	draft := TopicDraft{Topic: topic}
	for rows.Next() {
		var m TopicEvidence
		var updated int64
		if err := rows.Scan(&m.Key, &m.Version, &m.Title, &m.Text, &updated); err != nil {
			return TopicDraft{}, err
		}
		m.UpdatedAt = time.UnixMilli(updated).UTC()
		draft.Evidence = append(draft.Evidence, m)
	}
	if err := rows.Err(); err != nil {
		return TopicDraft{}, err
	}
	if len(draft.Evidence) == 0 {
		return TopicDraft{}, fmt.Errorf("%w: topic needs memory entries", ErrInvalid)
	}
	return draft, tx.Commit()
}

func readSynthesis(ctx context.Context, tx *sql.Tx, topicID int64, project string) (*TopicSynthesis, error) {
	var summary TopicSynthesis
	var evidence string
	var updated int64
	err := tx.QueryRowContext(ctx, `SELECT s.text,s.evidence,s.updated_at FROM topic_syntheses s
		WHERE s.topic_id=? AND NOT EXISTS (
			SELECT 1 FROM json_each(s.evidence) e
			WHERE NOT EXISTS (
				SELECT 1 FROM topic_members tm JOIN active_memories m ON m.id=tm.memory_id
				WHERE tm.topic_id=s.topic_id AND m.project=?
					AND m.key=json_extract(e.value,'$.key') AND m.version=json_extract(e.value,'$.version')
			)
		)`, topicID, project).Scan(&summary.Text, &evidence, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(evidence), &summary.References); err != nil {
		return nil, err
	}
	summary.UpdatedAt = time.UnixMilli(updated).UTC()
	return &summary, nil
}

func (s *Store) PublishSynthesis(ctx context.Context, ref Ref, input WriteSynthesis, version string) (Topic, error) {
	if !ValidRef(ref) || version == "" || version == "*" || !validText(input.Text, SynthesisBytes) ||
		strings.TrimSpace(input.Text) == "" || len(input.References) == 0 || len(input.References) > 20 {
		return Topic{}, fmt.Errorf("%w: synthesis requires text, evidence, and a topic version", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Topic{}, err
	}
	defer tx.Rollback()
	var id int64
	var current string
	err = tx.QueryRowContext(ctx, "SELECT id,version FROM topics WHERE project=? AND key=?", ref.Project, ref.Key).Scan(&id, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, ErrNotFound
	}
	if err != nil {
		return Topic{}, err
	}
	if current != version {
		return Topic{}, ErrConflict
	}
	seen := make(map[string]bool, len(input.References))
	for _, cited := range input.References {
		if !slug.MatchString(cited.Key) || seen[cited.Key] || cited.Version == "" {
			return Topic{}, fmt.Errorf("%w: malformed or duplicated citation", ErrInvalid)
		}
		seen[cited.Key] = true
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM topic_members tm JOIN active_memories m ON m.id=tm.memory_id
			WHERE tm.topic_id=? AND m.project=? AND m.key=? AND m.version=?
		)`, id, ref.Project, cited.Key, cited.Version).Scan(&ok)
		if err != nil {
			return Topic{}, err
		}
		if !ok {
			return Topic{}, ErrConflict
		}
	}
	evidence, err := json.Marshal(input.References)
	if err != nil {
		return Topic{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO topic_syntheses(topic_id,text,evidence,updated_at) VALUES (?,?,?,?)
		ON CONFLICT(topic_id) DO UPDATE SET text=excluded.text,evidence=excluded.evidence,updated_at=excluded.updated_at`,
		id, input.Text, string(evidence), time.Now().UnixMilli())
	if err != nil {
		return Topic{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE topics SET version=lower(hex(randomblob(16))) WHERE id=?", id); err != nil {
		return Topic{}, err
	}
	topic, err := readTopic(ctx, tx, ref, "")
	if err != nil {
		return Topic{}, err
	}
	return topic, tx.Commit()
}
