package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestExistingDatabaseBackfillsTopicsWithoutReplacingContext(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "memora.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.ExecContext(ctx, schema+`
		INSERT INTO memories(project,key,title,text,source,version,updated_at)
		VALUES ('memora','existing','Search','Keep FTS5 enabled.','','old',42);
		INSERT INTO contexts(project,text,version,updated_at) VALUES ('memora','Manual project guidance','context-old',42);
		PRAGMA user_version=1;`)
	closeErr := old.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("build legacy database: %v %v", err, closeErr)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	found, err := s.Search(ctx, nil, "FTS5", 10)
	if err != nil || len(found) != 1 || found[0].Key != "existing" {
		t.Fatalf("unchanged search: %+v %v", found, err)
	}
	job, err := s.NextRefresh(ctx)
	if err != nil || len(job.Changes) != 1 || job.Changes[0].Key != "existing" || job.MayRewriteContext {
		t.Fatalf("backfill: %+v %v", job, err)
	}
	if err := s.FinishRefresh(ctx, job, Revision{Topics: []TopicEdit{{Key: "search", WriteTopic: WriteTopic{
		Title: "Search", Description: "Full-text configuration", Keys: []string{"existing"},
	}}}}); err != nil {
		t.Fatal(err)
	}
	start, err := s.Startup(ctx, "memora", "")
	if err != nil || start.Project == nil || start.Project.Version != "context-old" || len(start.Topics) != 1 {
		t.Fatalf("startup after backfill: %+v %v", start, err)
	}
	if _, err := s.NextRefresh(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("completed migration work still pending: %v", err)
	}
}

func TestRefreshConsumesEveryBatchAndRejectsStalePublication(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "memora.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := range 26 {
		if _, err := s.PutMemory(ctx, Ref{Project: "memora", Key: fmt.Sprintf("key-%02d", i)}, WriteMemory{Text: "A durable note"}, Condition{}); err != nil {
			t.Fatal(err)
		}
	}
	due := func() {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, "UPDATE refresh SET due=0"); err != nil {
			t.Fatal(err)
		}
	}
	due()
	first, err := s.NextRefresh(ctx)
	if err != nil || len(first.Changes) != 12 {
		t.Fatalf("first batch: %+v %v", first, err)
	}
	// A correction received while the model is computing invalidates that proposal.
	if _, err := s.PutMemory(ctx, Ref{Project: "memora", Key: "key-00"}, WriteMemory{Text: "Updated note"}, Condition{}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRefresh(ctx, first, Revision{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale batch was acknowledged: %v", err)
	}
	due()
	seen := map[string]int{}
	for range 3 {
		job, err := s.NextRefresh(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, change := range job.Changes {
			seen[change.Key]++
			if change.Key == "key-00" && change.Text != "Updated note" {
				t.Fatalf("stale correction: %+v", change)
			}
		}
		if err := s.FinishRefresh(ctx, job, Revision{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 26 {
		t.Fatalf("missed entries across bounded batches: %v", seen)
	}
	for key, count := range seen {
		if count != 1 {
			t.Fatalf("processed %s %d times", key, count)
		}
	}
	if _, err := s.NextRefresh(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("completed work still pending: %v", err)
	}

	original := "archive only"
	if _, err := s.PutMemory(ctx, Ref{Project: "memora", Key: "key-00"}, WriteMemory{Text: "Updated note", Original: &original}, Condition{}); err != nil {
		t.Fatal(err)
	}
	due()
	if _, err := s.NextRefresh(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("original-only edit scheduled inference: %v", err)
	}
}
