package store

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Hit struct {
	Ref
	Title       string `json:"title,omitempty"`
	Excerpt     string `json:"excerpt"`
	Source      string `json:"source,omitempty"`
	HasOriginal bool   `json:"has_original"`
	Path        string `json:"path,omitempty"`
}

func (s *Store) Search(ctx context.Context, project *string, query string, limit int) ([]Hit, error) {
	return search(ctx, s.db, project, query, limit)
}

func search(ctx context.Context, db queryer, project *string, query string, limit int) ([]Hit, error) {
	if project != nil && !ValidProject(*project) || !validText(query, 512) || limit < 1 || limit > 50 {
		return nil, ErrInvalid
	}

	query = strings.TrimSpace(query)
	terms := searchTerms(query)
	if query != "" && len(terms) == 0 {
		return []Hit{}, nil
	}

	var args []any
	var where []string
	if project != nil {
		where = append(where, "m.project=?")
		args = append(args, *project)
	}
	var indexed, short []string
	for _, term := range terms {
		if utf8.RuneCountInString(term) >= 3 {
			indexed = append(indexed, `"`+strings.ReplaceAll(term, `"`, `""`)+`"`)
		} else {
			short = append(short, term)
		}
	}
	var candidates []string
	if len(indexed) > 0 {
		candidates = append(candidates, "m.id IN (SELECT rowid FROM memory_search WHERE memory_search MATCH ?)")
		args = append(args, strings.Join(indexed, " OR "))
	}
	if len(short) > 0 {
		candidates = append(candidates, `EXISTS (SELECT 1 FROM json_each(?) term
			WHERE instr(lower(m.title),term.value)>0 OR instr(lower(m.text),term.value)>0)`)
		raw, _ := json.Marshal(short)
		args = append(args, string(raw))
	}
	if len(candidates) > 0 {
		where = append(where, "("+strings.Join(candidates, " OR ")+")")
	}
	statement := "SELECT " + memoryColumns + " FROM active_memories m"
	if len(where) > 0 {
		statement += " WHERE " + strings.Join(where, " AND ")
	}
	statement += " ORDER BY "
	if query != "" {
		statement += `(instr(lower(m.title),lower(?))>0) DESC,
			(instr(lower(m.text),lower(?))>0) DESC,
			(SELECT sum((instr(lower(m.title),term.value)>0)*2+(instr(lower(m.text),term.value)>0))
				FROM json_each(?) term) DESC,`
		raw, _ := json.Marshal(terms)
		args = append(args, query, query, string(raw))
	}
	statement += "m.updated_at DESC,m.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, statement, args...)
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
		hits = append(hits, Hit{Ref: m.Ref, Title: m.Title, Excerpt: excerpt(m.Text, terms), Source: m.Source, HasOriginal: m.HasOriginal, Path: m.Path})
	}
	return hits, rows.Err()
}

// Han runs often contain whole sentences without spaces. Overlapping pieces
// allow a paragraph to match even when its wording differs around a keyword.
func searchTerms(query string) []string {
	runes := []rune(strings.TrimSpace(query))
	terms := []string{}
	seen := make(map[string]bool)
	add := func(token string) {
		token = lowerASCII(token)
		if token != "" && !seen[token] {
			seen[token] = true
			terms = append(terms, token)
		}
	}
	for start := 0; start < len(runes); {
		end := start + 1
		switch {
		case unicode.Is(unicode.Han, runes[start]):
			for end < len(runes) && unicode.Is(unicode.Han, runes[end]) {
				end++
			}
			if end-start <= 3 {
				add(string(runes[start:end]))
			} else {
				for i := start; i+1 < end; i++ {
					if i+2 < end {
						add(string(runes[i : i+3]))
					}
					add(string(runes[i : i+2]))
				}
			}
		case wordCharacter(runes[start]):
			for end < len(runes) && wordCharacter(runes[end]) && !unicode.Is(unicode.Han, runes[end]) {
				end++
			}
			word := strings.TrimRight(string(runes[start:end]), ".:/@")
			if strings.ContainsFunc(word, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
				add(word)
			}
		}
		start = end
	}
	return terms
}

func wordCharacter(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || strings.ContainsRune("._-:/@+#", r)
}

func lowerASCII(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, text)
}

func excerpt(text string, terms []string) string {
	const width = 240
	chars := []rune(text)
	if len(chars) <= width {
		return text
	}
	pos, best := 0, 0
	lower := lowerASCII(text)
	for _, term := range terms {
		if len(term) > best {
			if match := strings.Index(lower, term); match >= 0 {
				best = len(term)
				pos = max(0, utf8.RuneCountInString(text[:match])-60)
			}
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
