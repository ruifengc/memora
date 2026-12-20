package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestDreamLifecycle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db")
	s, e := Open(ctx, path)
	if e != nil {
		t.Fatal(e)
	}
	secret := "private-original"
	for _, key := range []string{"a", "b", "c"} {
		_, e = s.PutMemory(ctx, Ref{Key: key}, WriteMemory{Text: "searchable " + key, Original: &secret}, Condition{})
		if e != nil {
			t.Fatal(e)
		}
	}
	j, e := s.StartDream(ctx, DreamRequest{})
	if e != nil || j.Total != 3 {
		t.Fatal(j, e)
	}
	if _, e = s.StartDream(ctx, DreamRequest{}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(ctx, path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	b, e := s.NextReview(ctx)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), secret) {
		t.Fatal("original sent")
	}
	if e = s.CompleteReview(ctx, b, []Decision{{Key: "x", Action: "archive", Reason: "invalid"}}); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	e = s.CompleteReview(ctx, b, []Decision{{Key: "a", Action: "rewrite", Text: "short", Reason: "compress"}, {Key: "b", Action: "supersede", Target: "c", Reason: "corrected"}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.GetMemory(ctx, Ref{Key: "b"}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.PublishDream(ctx, j.ID, []int{0, 1}); e != nil {
		t.Fatal(e)
	}
	if orig, e := s.GetOriginal(ctx, Ref{Key: "a"}); e != nil || orig != secret {
		t.Fatal(e)
	}
	if hits, e := s.Search(ctx, nil, "searchable", 10); e != nil || len(hits) != 1 || hits[0].Key != "c" {
		t.Fatal(hits, e)
	}
	if j, e = s.StartDream(ctx, DreamRequest{}); e != nil || j.Total != 0 {
		t.Fatal(j, e)
	}
	list, e := s.Archives(ctx, 0)
	if e != nil || len(list) != 1 {
		t.Fatal(e)
	}
	if e = s.Restore(ctx, list[0].Ref, list[0].Version); e != nil {
		t.Fatal(e)
	}
	j, e = s.StartDream(ctx, DreamRequest{Mode: "deep"})
	if e != nil {
		t.Fatal(e)
	}
	b, e = s.NextReview(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.CompleteReview(ctx, b, []Decision{{Key: "a", Action: "archive", Reason: "obsolete"}}); e != nil {
		t.Fatal(e)
	}
	_, e = s.PutMemory(ctx, Ref{Key: "a"}, WriteMemory{Text: "new"}, Condition{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.PublishDream(ctx, j.ID, []int{0}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	if e = s.StopDream(ctx, j.ID, false); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Dreams(ctx); e != nil {
		t.Fatal(e)
	}
}
