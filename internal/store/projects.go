package store

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf8"
)

// GlobalScope cannot collide with a valid project ID. JSON still uses "".
const GlobalScope = "~"

func projectPath(project string) string {
	if project == "" {
		project = GlobalScope
	}
	return "/v1/projects/" + project
}

type ProjectLink struct {
	Key         string      `json:"key"`
	ContextPath string      `json:"context_path"`
	Synopsis    string      `json:"synopsis,omitempty"`
	TopicTitles []string    `json:"topic_titles,omitempty"`
	Topics      []TopicLink `json:"topics,omitempty"`
}

type ProjectPage struct {
	Items []ProjectLink `json:"items"`
	Next  string        `json:"next,omitempty"`
}

func projectPage(ctx context.Context, db queryer, after string, limit int) (ProjectPage, error) {
	rows, err := db.QueryContext(ctx, `
		WITH projects AS (
			SELECT project FROM active_memories WHERE project > ?
			UNION SELECT project FROM contexts WHERE project > ? AND valid=1
			UNION SELECT project FROM topics WHERE project > ?
			ORDER BY project LIMIT ?
		)
		SELECT p.project, coalesce((SELECT text FROM contexts c WHERE c.project=p.project AND c.valid=1),''),
		(SELECT json_group_array(json_object('key',key,'title',title,'description',description)) FROM (
			SELECT t.key,t.title,t.description FROM topics t WHERE t.project=p.project
				AND EXISTS (SELECT 1 FROM topic_members tm WHERE tm.topic_id=t.id)
			ORDER BY t.updated_at DESC,t.key LIMIT 2
		))
		FROM projects p ORDER BY p.project`, after, after, after, limit+1)
	if err != nil {
		return ProjectPage{}, err
	}
	defer rows.Close()
	page := ProjectPage{Items: []ProjectLink{}}
	for rows.Next() {
		if len(page.Items) == limit {
			page.Next = page.Items[limit-1].Key
			break
		}
		var link ProjectLink
		var titles, synopsis string
		if err := rows.Scan(&link.Key, &synopsis, &titles); err != nil {
			return ProjectPage{}, err
		}
		var topics []TopicLink
		if err := json.Unmarshal([]byte(titles), &topics); err != nil {
			return ProjectPage{}, err
		}
		for _, topic := range topics {
			topic.Project = link.Key
			topic.Path = topicPath(topic.Ref)
			link.TopicTitles = append(link.TopicTitles, topic.Title)
			link.Topics = append(link.Topics, topic)
		}
		link.Synopsis = projectSynopsis(synopsis)
		link.ContextPath = "/v1/context?project=" + url.QueryEscape(link.Key)
		page.Items = append(page.Items, link)
	}
	return page, rows.Err()
}

func projectSynopsis(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	const limit = 160
	if len(value) <= limit {
		return value
	}
	end := limit
	for !utf8.RuneStart(value[end]) {
		end--
	}
	return strings.TrimSpace(value[:end]) + "…"
}

func projectCount(ctx context.Context, db queryer) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT count(*) FROM (
		SELECT project FROM active_memories WHERE project<>''
		UNION SELECT project FROM contexts WHERE project<>'' AND valid=1
		UNION SELECT project FROM topics WHERE project<>'')`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var count int
	if rows.Next() {
		err = rows.Scan(&count)
	}
	if err == nil {
		err = rows.Err()
	}
	return count, err
}
