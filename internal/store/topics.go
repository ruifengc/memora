package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type TopicLink struct {
	Ref
	Title       string `json:"title"`
	Description string `json:"description"`
	Path        string `json:"path"`
}

type Topic struct {
	TopicLink
	Entries   []Hit           `json:"entries"`
	Version   string          `json:"version"`
	Next      string          `json:"next,omitempty"`
	Synthesis *TopicSynthesis `json:"synthesis,omitempty"`
}

type WriteTopic struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Keys        []string `json:"keys"`
}

type TopicEdit struct {
	Key string `json:"key"`
	WriteTopic
}

func topicPath(ref Ref) string {
	if ref.Project == "" {
		return "/v1/topics/" + ref.Key
	}
	return "/v1/projects/" + ref.Project + "/topics/" + ref.Key
}

func startupMarkdown(result StartupContext) string {
	var text strings.Builder
	for _, c := range []*Context{result.Global, result.Project} {
		if c != nil && strings.TrimSpace(c.Text) != "" {
			if text.Len() > 0 {
				text.WriteString("\n\n")
			}
			if c.Project == "" {
				text.WriteString("## Personal memory\n\n")
			} else {
				text.WriteString("## Project memory\n\n")
			}
			text.WriteString(c.Text)
		}
	}
	var routes strings.Builder
	for _, topic := range result.Topics {
		line := fmt.Sprintf("- %s (%s) — %s\n", topic.Title, topic.Path, topic.Description)
		if routes.Len()+len(line) <= 2100 {
			routes.WriteString(line)
		}
	}
	if routes.Len() > 0 {
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString("## Memory topics\n\n")
		text.WriteString(routes.String())
	}
	if len(result.Projects) > 0 {
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString("## Project memory routes\n\n")
		var entries strings.Builder
		shown := 0
		for _, project := range result.Projects {
			base := fmt.Sprintf("- %s (%s)", project.Key, project.ContextPath)
			line := base
			if project.Synopsis != "" {
				line += " — " + project.Synopsis
			}
			if len(project.Topics) > 0 {
				var hints []string
				for _, topic := range project.Topics {
					hint := topic.Title
					if topic.Description != "" {
						hint += ": " + topic.Description
					}
					hints = append(hints, hint)
				}
				line += " · Topics: " + strings.Join(hints, "; ")
			}
			if entries.Len()+len(line)+1 > 1600 {
				line = base
			}
			if entries.Len()+len(line)+1 <= 1600 {
				entries.WriteString(line + "\n")
				shown++
			}
		}
		text.WriteString(entries.String())
		fmt.Fprintf(&text, "\nShowing %d of %d projects. Browse the complete directory at %s.", shown, result.ProjectCount, result.ProjectIndex)
	}
	return strings.TrimSpace(text.String())
}

func (s *Store) ListTopics(ctx context.Context, project string) ([]TopicLink, error) {
	if !ValidProject(project) {
		return nil, ErrInvalid
	}
	return listTopics(ctx, s.db, project, 0)
}

type TopicPage struct {
	Items []TopicLink `json:"items"`
	Next  string      `json:"next,omitempty"`
}

// TopicsPage is an opt-in bounded directory ordered by stable topic keys.
func (s *Store) TopicsPage(ctx context.Context, project, after string, limit int) (TopicPage, error) {
	if !ValidProject(project) || after != "" && !slug.MatchString(after) || limit < 1 || limit > 100 {
		return TopicPage{}, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT key,title,description FROM topics t
		WHERE project=? AND key>? AND EXISTS (SELECT 1 FROM topic_members WHERE topic_id=t.id)
		ORDER BY key LIMIT ?`, project, after, limit+1)
	if err != nil {
		return TopicPage{}, err
	}
	defer rows.Close()
	out := TopicPage{Items: []TopicLink{}}
	for rows.Next() {
		item := TopicLink{Ref: Ref{Project: project}}
		if err := rows.Scan(&item.Key, &item.Title, &item.Description); err != nil {
			return TopicPage{}, err
		}
		if len(out.Items) == limit {
			out.Next = out.Items[len(out.Items)-1].Key
			break
		}
		item.Path = topicPath(item.Ref)
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func listTopics(ctx context.Context, q queryer, project string, limit int) ([]TopicLink, error) {
	query := `SELECT key,title,description FROM topics t WHERE project=?
		AND EXISTS (SELECT 1 FROM topic_members WHERE topic_id=t.id)
		ORDER BY updated_at DESC,key`
	if limit <= 0 {
		limit = -1
	}
	rows, err := q.QueryContext(ctx, query+" LIMIT ?", project, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []TopicLink{}
	for rows.Next() {
		topic := TopicLink{Ref: Ref{Project: project}}
		if err := rows.Scan(&topic.Key, &topic.Title, &topic.Description); err != nil {
			return nil, err
		}
		topic.Path = topicPath(topic.Ref)
		result = append(result, topic)
	}
	return result, rows.Err()
}

func (s *Store) GetTopic(ctx context.Context, ref Ref, after string) (Topic, error) {
	if !ValidRef(ref) || after != "" && !slug.MatchString(after) {
		return Topic{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Topic{}, err
	}
	defer tx.Rollback()
	result, err := readTopic(ctx, tx, ref, after)
	if err != nil {
		return Topic{}, err
	}
	return result, tx.Commit()
}

func readTopic(ctx context.Context, tx *sql.Tx, ref Ref, after string) (Topic, error) {
	result := Topic{TopicLink: TopicLink{Ref: ref, Path: topicPath(ref)}, Entries: []Hit{}}
	var id int64
	err := tx.QueryRowContext(ctx, "SELECT id,title,description,version FROM topics WHERE project=? AND key=?", ref.Project, ref.Key).
		Scan(&id, &result.Title, &result.Description, &result.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return Topic{}, ErrNotFound
	}
	if err != nil {
		return Topic{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.key,m.title,substr(m.text,1,241),m.source,
		m.original IS NOT NULL OR EXISTS(SELECT 1 FROM observations o WHERE o.memory_id=m.id AND o.original IS NOT NULL)
		FROM topic_members tm JOIN memories m ON m.id=tm.memory_id WHERE tm.topic_id=? AND m.key>?
		ORDER BY m.key LIMIT 33`, id, after)
	if err != nil {
		return Topic{}, err
	}
	defer rows.Close()
	for rows.Next() {
		hit := Hit{Ref: Ref{Project: ref.Project}}
		if err := rows.Scan(&hit.Key, &hit.Title, &hit.Excerpt, &hit.Source, &hit.HasOriginal); err != nil {
			return Topic{}, err
		}
		if len(result.Entries) == 32 {
			result.Next = result.Entries[len(result.Entries)-1].Key
			break
		}
		hit.Excerpt = excerpt(hit.Excerpt, nil)
		hit.Path = memoryPath(hit.Ref)
		result.Entries = append(result.Entries, hit)
	}
	if err := rows.Err(); err != nil {
		return Topic{}, err
	}
	if err := rows.Close(); err != nil {
		return Topic{}, err
	}
	result.Synthesis, err = readSynthesis(ctx, tx, id, ref.Project)
	return result, err
}

func (s *Store) PutTopic(ctx context.Context, ref Ref, input WriteTopic, condition Condition) (Topic, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Topic{}, err
	}
	defer tx.Rollback()
	var current string
	err = tx.QueryRowContext(ctx, "SELECT version FROM topics WHERE project=? AND key=?", ref.Project, ref.Key).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Topic{}, err
	}
	if err := compare(current, condition); err != nil {
		return Topic{}, err
	}
	if err := writeTopic(ctx, tx, ref, input, true); err != nil {
		return Topic{}, err
	}
	// Invalidate in-flight proposals that were based on the old catalog.
	if _, err := tx.ExecContext(ctx, `UPDATE refresh SET generation=generation+1,
		published=CASE WHEN published=generation THEN generation+1 ELSE published END WHERE project=?`, ref.Project); err != nil {
		return Topic{}, err
	}
	topic, err := readTopic(ctx, tx, ref, "")
	if err != nil {
		return Topic{}, err
	}
	return topic, tx.Commit()
}

func writeTopic(ctx context.Context, tx *sql.Tx, ref Ref, input WriteTopic, replace bool) error {
	title, description := strings.TrimSpace(input.Title), strings.TrimSpace(input.Description)
	if !ValidRef(ref) || title == "" || !validText(title, 96) || !validText(description, 192) ||
		strings.ContainsAny(title+description, "\r\n") || len(input.Keys) > 64 || !replace && len(input.Keys) == 0 {
		return fmt.Errorf("%w: invalid topic, single-line title or description, or memory keys", ErrInvalid)
	}
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO topics(project,key,title,description,version,updated_at)
		VALUES (?,?,?,?,lower(hex(randomblob(16))),?)
		ON CONFLICT(project,key) DO UPDATE SET title=excluded.title,description=excluded.description,
			version=excluded.version,updated_at=CASE
				WHEN topics.title<>excluded.title OR topics.description<>excluded.description THEN excluded.updated_at
				ELSE topics.updated_at END RETURNING id`,
		ref.Project, ref.Key, title, description, time.Now().UnixMilli()).Scan(&id)
	if err != nil {
		return err
	}
	if replace {
		if _, err := tx.ExecContext(ctx, "DELETE FROM topic_members WHERE topic_id=?", id); err != nil {
			return err
		}
	}
	for _, key := range input.Keys {
		var memoryID int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM memories WHERE project=? AND key=?", ref.Project, key).Scan(&memoryID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: unknown topic entry %q", ErrInvalid, key)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_members(topic_id,memory_id) VALUES (?,?)
			ON CONFLICT DO NOTHING`, id, memoryID); err != nil {
			return err
		}
	}
	return nil
}

func touchTopics(ctx context.Context, tx *sql.Tx, ref Ref) error {
	_, err := tx.ExecContext(ctx, `UPDATE topics SET version=lower(hex(randomblob(16)))
		WHERE id IN (SELECT tm.topic_id FROM topic_members tm JOIN memories m ON m.id=tm.memory_id
			WHERE m.project=? AND m.key=?)`, ref.Project, ref.Key)
	return err
}
