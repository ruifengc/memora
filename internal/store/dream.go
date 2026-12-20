package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type DreamRequest struct {
	Project *string `json:"project,omitempty"`
	Key     string  `json:"key,omitempty"`
	Mode    string  `json:"mode"`
}
type Decision struct {
	Key    string `json:"key"`
	Action string `json:"action"`
	Reason string `json:"reason"`
	Text   string `json:"text,omitempty"`
	Target string `json:"target,omitempty"`
}
type Proposal struct {
	Decision
	Before   Memory  `json:"before"`
	Evidence *Memory `json:"evidence,omitempty"`
}
type DreamJob struct {
	DreamRequest
	ID       string     `json:"id"`
	State    string     `json:"state"`
	Created  time.Time  `json:"created"`
	Total    int        `json:"total"`
	Done     int        `json:"done"`
	Changes  []Proposal `json:"changes"`
	Approved []int      `json:"approved,omitempty"`
}
type stamp struct {
	Ref
	Version string
}
type plan struct {
	DreamJob
	Items        []stamp
	ScopeVersion string
	Support      []stamp
}
type Review struct {
	ID      string
	Cursor  int
	Notes   []Memory
	Support []Memory
}

func (s *Store) StartDream(ctx context.Context, q DreamRequest) (DreamJob, error) {
	if q.Mode == "" {
		q.Mode = "incremental"
	}
	if q.Mode != "incremental" && q.Mode != "deep" || q.Project != nil && !ValidProject(*q.Project) || q.Key != "" && (q.Project == nil || !slug.MatchString(q.Key)) {
		return DreamJob{}, ErrInvalid
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return DreamJob{}, e
	}
	defer tx.Rollback()
	var busy bool
	if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM dream_jobs WHERE state='running')").Scan(&busy); e != nil {
		return DreamJob{}, e
	}
	if busy {
		return DreamJob{}, ErrConflict
	}
	var id [16]byte
	rand.Read(id[:])
	p := plan{DreamJob: DreamJob{DreamRequest: q, ID: hex.EncodeToString(id[:]), Created: time.Now().UTC(), State: "running", Changes: []Proposal{}}}
	if q.Key != "" {
		e = tx.QueryRowContext(ctx, "SELECT version FROM topics WHERE project=? AND key=?", q.Project, q.Key).Scan(&p.ScopeVersion)
		if errors.Is(e, sql.ErrNoRows) {
			return DreamJob{}, ErrNotFound
		}
		if e != nil {
			return DreamJob{}, e
		}
	}
	rows, e := tx.QueryContext(ctx, `SELECT m.project,m.key,m.version FROM active_memories m LEFT JOIN dream_reviews r ON r.memory_id=m.id
 WHERE (? IS NULL OR m.project=?) AND (?='' OR EXISTS(SELECT 1 FROM topic_members tm JOIN topics t ON t.id=tm.topic_id WHERE tm.memory_id=m.id AND t.key=?))
 AND (?='deep' OR r.reviewed_version IS NOT m.version OR r.next_review_at<=?)
 ORDER BY m.project,(SELECT min(topic_id) FROM topic_members WHERE memory_id=m.id),m.title,m.key`, q.Project, q.Project, q.Key, q.Key, q.Mode, p.Created.UnixMilli())
	if e != nil {
		return DreamJob{}, e
	}
	defer rows.Close()
	for rows.Next() {
		var v stamp
		if e = rows.Scan(&v.Project, &v.Key, &v.Version); e != nil {
			return DreamJob{}, e
		}
		p.Items = append(p.Items, v)
	}
	if e = rows.Err(); e != nil {
		return DreamJob{}, e
	}
	p.Total = len(p.Items)
	if p.Total == 0 {
		p.State = "published"
	}
	data, e := json.Marshal(p)
	if e != nil {
		return DreamJob{}, e
	}
	_, e = tx.ExecContext(ctx, "INSERT INTO dream_jobs VALUES(?,?,0,?)", p.ID, p.State, string(data))
	if e != nil {
		return DreamJob{}, e
	}
	return p.DreamJob, tx.Commit()
}

func readPlan(row *sql.Row) (plan, error) {
	var p plan
	var data string
	e := row.Scan(&data)
	if errors.Is(e, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if e != nil {
		return p, e
	}
	e = json.Unmarshal([]byte(data), &p)
	return p, e
}
func (s *Store) Dream(ctx context.Context, id string) (DreamJob, error) {
	p, e := readPlan(s.db.QueryRowContext(ctx, "SELECT data FROM dream_jobs WHERE id=?", id))
	return p.DreamJob, e
}
func (s *Store) Dreams(ctx context.Context) ([]DreamJob, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT json_remove(data,'$.Items','$.Support','$.changes') FROM dream_jobs ORDER BY rowid DESC LIMIT 30")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	jobs := []DreamJob{}
	for rows.Next() {
		var data string
		var j DreamJob
		if e = rows.Scan(&data); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(data), &j); e != nil {
			return nil, e
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}
func savePlan(ctx context.Context, tx *sql.Tx, p plan) error {
	data, e := json.Marshal(p)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, "UPDATE dream_jobs SET data=?,state=?,cursor=? WHERE id=?", string(data), p.State, p.Done, p.ID)
	if e != nil {
		return e
	}
	return tx.Commit()
}

func (s *Store) NextReview(ctx context.Context) (Review, error) {
	var b Review
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return b, e
	}
	defer tx.Rollback()
	p, e := readPlan(tx.QueryRowContext(ctx, "SELECT data FROM dream_jobs WHERE state='running'"))
	if e != nil {
		return b, e
	}
	b.ID = p.ID
	b.Cursor = p.Done
	project := p.Items[p.Done].Project
	keys := []string{}
	size := 0
	for _, v := range p.Items[p.Done:] {
		if v.Project != project || len(keys) >= 6 || size >= 12000 {
			break
		}
		m, e := getMemory(ctx, tx, v.Ref)
		if e != nil {
			return b, e
		}
		if m.Version != v.Version {
			return b, ErrConflict
		}
		keys = append(keys, m.Key)
		size += len(m.Text)
		b.Notes = append(b.Notes, m)
	}
	raw, _ := json.Marshal(keys)
	rows, e := tx.QueryContext(ctx, `WITH selected AS (SELECT id,title,text FROM active_memories WHERE project=? AND key IN (SELECT value FROM json_each(?))),
 peers AS (SELECT target_id id,1 priority FROM memory_relations WHERE source_id IN (SELECT id FROM selected)
 UNION ALL SELECT source_id,1 FROM memory_relations WHERE target_id IN (SELECT id FROM selected)
 UNION ALL SELECT memory_id,2 FROM topic_members WHERE topic_id IN (SELECT topic_id FROM topic_members WHERE memory_id IN (SELECT id FROM selected))
 UNION ALL SELECT id,0 FROM active_memories WHERE project=? AND (text IN (SELECT text FROM selected) OR (title<>'' AND title IN (SELECT title FROM selected))))
 SELECT `+memoryColumns+` FROM active_memories m JOIN peers ON peers.id=m.id WHERE m.project=? AND m.id NOT IN (SELECT id FROM selected)
 GROUP BY m.id ORDER BY min(priority),m.updated_at DESC,m.id LIMIT 4`, project, string(raw), project, project)
	if e != nil {
		return b, e
	}
	defer rows.Close()
	for rows.Next() {
		m, e := scanMemory(rows)
		if e != nil {
			return b, e
		}
		if size+len(m.Text) <= 36000 {
			b.Support = append(b.Support, m)
			size += len(m.Text)
		}
	}
	return b, rows.Err()
}

func (s *Store) CompleteReview(ctx context.Context, b Review, ds []Decision) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	p, e := readPlan(tx.QueryRowContext(ctx, "SELECT data FROM dream_jobs WHERE id=?", b.ID))
	if e != nil {
		return e
	}
	if p.State != "running" || p.Done != b.Cursor || len(b.Notes) == 0 || ds == nil {
		return ErrConflict
	}
	notes := map[string]Memory{}
	all := map[string]Memory{}
	for _, m := range b.Notes {
		notes[m.Key] = m
		all[m.Key] = m
	}
	for _, m := range b.Support {
		all[m.Key] = m
	}
	for _, d := range ds {
		m, ok := notes[d.Key]
		if !ok || strings.TrimSpace(d.Reason) == "" || !validText(d.Reason, 1200) {
			return ErrInvalid
		}
		delete(notes, d.Key)
		change := Proposal{Decision: d, Before: m}
		if d.Target != "" {
			t, ok := all[d.Target]
			if !ok || t.Key == d.Key || t.Project != m.Project {
				return ErrInvalid
			}
			change.Evidence = &t
		}
		switch d.Action {
		case "rewrite":
			if strings.TrimSpace(d.Text) == "" || !validText(d.Text, MemoryBytes) || d.Text == m.Text {
				return ErrInvalid
			}
		case "archive":
			if d.Text != "" || d.Target != "" {
				return ErrInvalid
			}
		case "supersede":
			if d.Target == "" || d.Text != "" {
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
		p.Changes = append(p.Changes, change)
	}
	for _, m := range b.Support {
		p.Support = append(p.Support, stamp{m.Ref, m.Version})
	}
	p.Done += len(b.Notes)
	if p.Done == p.Total {
		p.State = "ready"
	}
	return savePlan(ctx, tx, p)
}

func (s *Store) StopDream(ctx context.Context, id string, failed bool) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	p, e := readPlan(tx.QueryRowContext(ctx, "SELECT data FROM dream_jobs WHERE id=?", id))
	if e != nil {
		return e
	}
	if p.State != "running" && (failed || p.State != "ready") {
		return ErrConflict
	}
	p.State = "cancelled"
	if failed {
		p.State = "failed"
	}
	return savePlan(ctx, tx, p)
}

func (s *Store) PublishDream(ctx context.Context, id string, approved []int) (DreamJob, error) {
	var empty DreamJob
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return empty, e
	}
	defer tx.Rollback()
	p, e := readPlan(tx.QueryRowContext(ctx, "SELECT data FROM dream_jobs WHERE id=?", id))
	if e != nil {
		return empty, e
	}
	if p.State != "ready" {
		return empty, ErrConflict
	}
	if approved == nil {
		return empty, ErrInvalid
	}
	if p.Key != "" {
		var ver string
		if e = tx.QueryRowContext(ctx, "SELECT version FROM topics WHERE project=? AND key=?", p.Project, p.Key).Scan(&ver); e != nil || ver != p.ScopeVersion {
			return empty, ErrConflict
		}
	}
	changed := map[Ref]bool{}
	proposed := map[Ref]bool{}
	for _, c := range p.Changes {
		proposed[c.Before.Ref] = true
	}
	for _, i := range approved {
		if i < 0 || i >= len(p.Changes) || changed[p.Changes[i].Before.Ref] {
			return empty, ErrInvalid
		}
		changed[p.Changes[i].Before.Ref] = true
	}
	now := time.Now()
	for _, v := range p.Support {
		m, e := getMemory(ctx, tx, v.Ref)
		if e != nil || m.Version != v.Version {
			return empty, ErrConflict
		}
	}
	for _, v := range p.Items {
		if proposed[v.Ref] && !changed[v.Ref] {
			continue
		}
		m, e := getMemory(ctx, tx, v.Ref)
		if e != nil || m.Version != v.Version {
			return empty, ErrConflict
		}
		if !changed[v.Ref] {
			_, e = tx.ExecContext(ctx, `INSERT OR REPLACE INTO dream_reviews SELECT id,version,?,? FROM active_memories WHERE project=? AND key=?`, now.UnixMilli(), now.AddDate(0, 1, 0).UnixMilli(), v.Project, v.Key)
			if e != nil {
				return empty, e
			}
		}
	}
	for _, i := range approved {
		c := p.Changes[i]
		m := c.Before
		if t := c.Evidence; t != nil {
			current, e := getMemory(ctx, tx, t.Ref)
			if e != nil || current.Version != t.Version || changed[t.Ref] {
				return empty, ErrConflict
			}
		}
		if c.Action == "rewrite" {
			var original *string
			e = tx.QueryRowContext(ctx, "SELECT original FROM memories WHERE project=? AND key=?", m.Project, m.Key).Scan(&original)
			if e == nil {
				_, e = putMemory(ctx, tx, m.Ref, WriteMemory{Title: m.Title, Text: c.Text, Source: m.Source, Original: original}, Condition{Match: m.Version})
			}
		} else {
			e = setArchived(ctx, tx, m.Ref, m.Version, true)
		}
		if e != nil {
			return empty, e
		}
	}
	for r := range changed {
		_, e = tx.ExecContext(ctx, "INSERT OR REPLACE INTO dream_reviews SELECT id,version,?,? FROM active_memories WHERE project=? AND key=?", now.UnixMilli(), now.AddDate(0, 1, 0).UnixMilli(), r.Project, r.Key)
		if e != nil {
			return empty, e
		}
	}
	p.State = "published"
	p.Approved = approved
	if e = savePlan(ctx, tx, p); e != nil {
		return empty, e
	}
	return p.DreamJob, nil
}

func setArchived(ctx context.Context, tx *sql.Tx, r Ref, version string, archive bool) error {
	if archive {
		if e := invalidateContext(ctx, tx, r); e != nil {
			return e
		}
		if e := touchTopics(ctx, tx, r); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, "DELETE FROM topic_members WHERE memory_id=(SELECT id FROM memories WHERE project=? AND key=?)", r.Project, r.Key); e != nil {
			return e
		}
	}
	now := time.Now().UnixMilli()
	res, e := tx.ExecContext(ctx, "UPDATE memories SET archived=?,version=lower(hex(randomblob(16))),updated_at=? WHERE project=? AND key=? AND version=? AND archived=?", archive, now, r.Project, r.Key, version, !archive)
	if e != nil {
		return e
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	return queue(ctx, tx, r, archive, now)
}

func (s *Store) Restore(ctx context.Context, r Ref, version string) error {
	if !ValidRef(r) || version == "" {
		return ErrInvalid
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = setArchived(ctx, tx, r, version, false); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) Archives(ctx context.Context, offset int) ([]Memory, error) {
	if offset < 0 {
		return nil, ErrInvalid
	}
	rows, e := s.db.QueryContext(ctx, "SELECT "+memoryColumns+" FROM memories m WHERE archived=1 ORDER BY updated_at DESC,id DESC LIMIT 30 OFFSET ?", offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []Memory{}
	for rows.Next() {
		m, e := scanMemory(rows)
		if e != nil {
			return nil, e
		}
		list = append(list, m)
	}
	return list, rows.Err()
}
