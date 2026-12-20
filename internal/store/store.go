package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	ContextBytes  = 2400
	MemoryBytes   = 24000
	OriginalBytes = 4 << 20
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("version has changed")
	ErrInvalid  = errors.New("invalid input")
	slug        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
)

type Store struct {
	db *sql.DB
}

type Ref struct {
	Project string `json:"project,omitempty"`
	Key     string `json:"key"`
}

type WriteMemory struct {
	Title    string  `json:"title,omitempty"`
	Text     string  `json:"text"`
	Source   string  `json:"source,omitempty"`
	Original *string `json:"original,omitempty"`
}

type Memory struct {
	Ref
	Title       string    `json:"title,omitempty"`
	Text        string    `json:"text"`
	Source      string    `json:"source,omitempty"`
	HasOriginal bool      `json:"has_original"`
	Version     string    `json:"version"`
	UpdatedAt   time.Time `json:"updated_at"`
	Path        string    `json:"path"`
}

type WriteContext struct {
	Text       string `json:"text"`
	References []Ref  `json:"references,omitempty"`
}

type Context struct {
	Project    string    `json:"project,omitempty"`
	Text       string    `json:"text"`
	References []Ref     `json:"references,omitempty"`
	Version    string    `json:"version"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type StartupContext struct {
	Projects     []ProjectLink `json:"projects,omitempty"`
	Next         string        `json:"next,omitempty"`
	ProjectCount int           `json:"project_count,omitempty"`
	Global       *Context      `json:"global,omitempty"`
	Project      *Context      `json:"project,omitempty"`
	Topics       []TopicLink   `json:"topics,omitempty"`
	Markdown     string        `json:"markdown,omitempty"`
}

type Condition struct {
	Match      string
	CreateOnly bool
}

//go:embed schema.sql
var schema string

//go:embed schema_v2.sql
var schemaV2 string

//go:embed schema_v3.sql
var schemaV3 string

//go:embed schema_v4.sql
var schemaV4 string

//go:embed schema_v5.sql
var schemaV5 string

func Open(ctx context.Context, path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// A single connection keeps writes ordered while each transaction updates
	// the row, its search index, and pending summary work together.
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}
	params := uri.Query()
	for _, value := range []string{"foreign_keys(1)", "journal_mode(WAL)", "busy_timeout(5000)"} {
		params.Add("_pragma", value)
	}
	uri.RawQuery = params.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		db.Close()
		return nil, err
	}
	var version int
	err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	if err == nil {
		switch version {
		case 0:
			_, err = tx.ExecContext(ctx, schema)
			if err != nil {
				break
			}
			fallthrough
		case 1:
			_, err = tx.ExecContext(ctx, schemaV2)
			if err != nil {
				break
			}
			fallthrough
		case 2:
			_, err = tx.ExecContext(ctx, schemaV3)
			if err != nil {
				break
			}
			fallthrough
		case 3:
			_, err = tx.ExecContext(ctx, schemaV4+"\nPRAGMA user_version=4;")
			if err != nil {
				break
			}
			fallthrough
		case 4:
			_, err = tx.ExecContext(ctx, schemaV5+"\nPRAGMA user_version=5;")
		case 5:
		default:
			err = fmt.Errorf("unsupported database schema version %d", version)
		}
	}
	if err != nil {
		tx.Rollback()
		db.Close()
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func ValidProject(project string) bool { return project == "" || slug.MatchString(project) }
func ValidRef(ref Ref) bool            { return ValidProject(ref.Project) && slug.MatchString(ref.Key) }

func validText(value string, maxBytes int) bool {
	return len(value) <= maxBytes && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func validateWrite(ref Ref, input WriteMemory) error {
	if !ValidRef(ref) {
		return fmt.Errorf("%w: invalid project or key", ErrInvalid)
	}
	if strings.TrimSpace(input.Text) == "" || !validText(input.Text, MemoryBytes) ||
		!validText(input.Title, 512) || !validText(input.Source, 2048) {
		return fmt.Errorf("%w: text is required and text, title or source exceeds its limit or contains invalid text", ErrInvalid)
	}
	if input.Original != nil && !validText(*input.Original, OriginalBytes) {
		return fmt.Errorf("%w: original exceeds its limit or contains invalid text", ErrInvalid)
	}
	return nil
}

func validateContext(project string, input WriteContext) error {
	if !ValidProject(project) || !validText(input.Text, ContextBytes) || len(input.References) > 24 {
		return fmt.Errorf("%w: invalid project, context exceeds %d bytes, or too many references", ErrInvalid, ContextBytes)
	}
	for _, ref := range input.References {
		if !ValidRef(ref) || ref.Project != project {
			return fmt.Errorf("%w: references must belong to the context scope", ErrInvalid)
		}
	}
	return nil
}

func compare(current string, condition Condition) error {
	if condition.CreateOnly && current != "" ||
		condition.Match == "*" && current == "" ||
		condition.Match != "" && condition.Match != "*" && condition.Match != current {
		return ErrConflict
	}
	return nil
}

type scanner interface{ Scan(...any) error }

const memoryColumns = `m.project, m.key, m.title, m.text, m.source,
	(m.original IS NOT NULL OR EXISTS (SELECT 1 FROM observations o WHERE o.memory_id=m.id AND o.original IS NOT NULL)),
	m.version, m.updated_at`

func scanMemory(row scanner) (Memory, error) {
	var m Memory
	var timestamp int64
	err := row.Scan(&m.Project, &m.Key, &m.Title, &m.Text, &m.Source, &m.HasOriginal, &m.Version, &timestamp)
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	m.UpdatedAt = time.UnixMilli(timestamp).UTC()
	m.Path = memoryPath(m.Ref)
	return m, err
}

func getMemory(ctx context.Context, tx *sql.Tx, ref Ref) (Memory, error) {
	return scanMemory(tx.QueryRowContext(ctx, "SELECT "+memoryColumns+" FROM active_memories m WHERE project=? AND key=?", ref.Project, ref.Key))
}

func (s *Store) PutMemory(ctx context.Context, ref Ref, input WriteMemory, condition Condition) (Memory, error) {
	if err := validateWrite(ref, input); err != nil {
		return Memory{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback()
	result, err := putMemory(ctx, tx, ref, input, condition)
	if err != nil {
		return Memory{}, err
	}
	return result, tx.Commit()
}

func putMemory(ctx context.Context, tx *sql.Tx, ref Ref, input WriteMemory, condition Condition) (Memory, error) {
	if err := validateWrite(ref, input); err != nil {
		return Memory{}, err
	}
	var current string
	var sameMemory, sameOriginal, archived bool
	err := tx.QueryRowContext(ctx, `SELECT version, title=? AND text=? AND source=?, original IS ?, archived
		FROM memories WHERE project=? AND key=?`, input.Title, input.Text, input.Source, input.Original, ref.Project, ref.Key).Scan(&current, &sameMemory, &sameOriginal, &archived)
	if archived {
		return Memory{}, ErrConflict
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Memory{}, err
	}
	if err := compare(current, condition); err != nil {
		return Memory{}, err
	}
	if !sameMemory || !sameOriginal {
		now := time.Now().UnixMilli()
		_, err = tx.ExecContext(ctx, `INSERT INTO memories(project,key,title,text,source,original,version,updated_at)
			VALUES (?,?,?,?,?,?,lower(hex(randomblob(16))),?)
			ON CONFLICT(project,key) DO UPDATE SET title=excluded.title,text=excluded.text,
				source=excluded.source,original=excluded.original,version=excluded.version,updated_at=excluded.updated_at`,
			ref.Project, ref.Key, input.Title, input.Text, input.Source, input.Original, now)
		if err != nil {
			return Memory{}, err
		}
		if err := touchTopics(ctx, tx, ref); err != nil {
			return Memory{}, err
		}
		if !sameMemory {
			if err := invalidateContext(ctx, tx, ref); err != nil {
				return Memory{}, err
			}
			if err := queue(ctx, tx, ref, false, now); err != nil {
				return Memory{}, err
			}
		}
	}
	result, err := getMemory(ctx, tx, ref)
	if err != nil {
		return Memory{}, err
	}
	return result, nil
}

func (s *Store) GetMemory(ctx context.Context, ref Ref) (Memory, error) {
	if !ValidRef(ref) {
		return Memory{}, ErrInvalid
	}
	return scanMemory(s.db.QueryRowContext(ctx, "SELECT "+memoryColumns+" FROM active_memories m WHERE project=? AND key=?", ref.Project, ref.Key))
}

func (s *Store) GetOriginal(ctx context.Context, ref Ref) (string, error) {
	if !ValidRef(ref) {
		return "", ErrInvalid
	}
	var original string
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(m.original,
		(SELECT o.original FROM observations o WHERE o.memory_id=m.id AND o.original IS NOT NULL
		 ORDER BY o.created_at DESC,o.id DESC LIMIT 1))
		FROM memories m WHERE m.project=? AND m.key=? AND
		(m.original IS NOT NULL OR EXISTS(SELECT 1 FROM observations o WHERE o.memory_id=m.id AND o.original IS NOT NULL))`, ref.Project, ref.Key).Scan(&original)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return original, err
}

func (s *Store) DeleteMemory(ctx context.Context, ref Ref, condition Condition) error {
	if !ValidRef(ref) {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	var version string
	err = tx.QueryRowContext(ctx, `SELECT id,version FROM memories WHERE project=? AND key=?`, ref.Project, ref.Key).Scan(&id, &version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := compare(version, condition); err != nil {
		return err
	}
	if version == "" {
		return nil
	}
	now := time.Now().UnixMilli()
	if err := invalidateContext(ctx, tx, ref); err != nil {
		return err
	}
	if err := touchTopics(ctx, tx, ref); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM memories WHERE id=?", id); err != nil {
		return err
	}
	if err = queue(ctx, tx, ref, true, now); err != nil {
		return err
	}
	return tx.Commit()
}
