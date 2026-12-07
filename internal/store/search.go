package store

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

type Hit struct {
	Ref
	Title       string `json:"title,omitempty"`
	Excerpt     string `json:"excerpt"`
	Source      string `json:"source,omitempty"`
	HasOriginal bool   `json:"has_original"`
}

func (s *Store) Search(ctx context.Context, project *string, query string, limit int) ([]Hit, error) {
	if project != nil && !ValidProject(*project) || !validText(query, 512) || limit < 1 || limit > 50 {
		return nil, ErrInvalid
	}
	var args []any
	var where []string
	if project != nil {
		where = append(where, "m.project=?")
		args = append(args, *project)
	}
	long, short := searchTerms(query)
	var predicates []string
	if len(long) > 0 {
		predicates = append(predicates, "m.id IN (SELECT rowid FROM memory_search WHERE memory_search MATCH ?)")
		args = append(args, strings.Join(long, " OR "))
	}
	for _, word := range short {
		predicates = append(predicates, "(instr(lower(m.title),lower(?))>0 OR instr(lower(m.text),lower(?))>0)")
		args = append(args, word, word)
	}
	if len(predicates) > 0 {
		where = append(where, "("+strings.Join(predicates, " OR ")+")")
	}
	statement := "SELECT " + memoryColumns + " FROM memories m"
	if len(where) > 0 {
		statement += " WHERE " + strings.Join(where, " AND ")
	}
	if query = strings.TrimSpace(query); query != "" {
		statement += " ORDER BY (instr(lower(m.title),lower(?))>0) DESC,(instr(lower(m.text),lower(?))>0) DESC,"
		args = append(args, query, query)
	} else {
		statement += " ORDER BY "
	}
	statement += "m.updated_at DESC,m.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := []Hit{}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		hits = append(hits, Hit{Ref: m.Ref, Title: m.Title, Excerpt: excerpt(m.Text, query), Source: m.Source, HasOriginal: m.HasOriginal})
	}
	return hits, rows.Err()
}

func searchTerms(query string) (long, short []string) {
	words := strings.Fields(query)
	if len(words) > 12 {
		words = words[:12]
	}
	for _, word := range words {
		if utf8.RuneCountInString(word) >= 3 {
			long = append(long, fmt.Sprintf("\"%s\"", strings.ReplaceAll(word, "\"", "\"\"")))
		} else {
			short = append(short, word)
		}
	}
	return
}

func excerpt(text, query string) string {
	const width = 240
	chars := []rune(text)
	if len(chars) <= width {
		return text
	}
	pos := 0
	for _, word := range strings.Fields(query) {
		// Locating the term in the original text keeps offsets correct for
		// Unicode case folds whose UTF-8 lengths differ.
		match := strings.Index(text, word)
		if match >= 0 {
			pos = max(0, utf8.RuneCountInString(text[:match])-60)
			break
		}
	}
	before, after := "", ""
	if pos > 0 {
		before = "…"
	}
	if pos+width < len(chars) {
		after = "…"
	}
	return before + string(chars[pos:min(len(chars), pos+width)]) + after
}
