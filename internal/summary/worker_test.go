package summary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ruifengc/aether-go/adapters"
	"github.com/ruifengc/memora/internal/store"
)

func TestAutomaticProjectionViaAetherAndManualPublicationWins(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "memora.db")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ref := store.Ref{Project: "memora", Key: "deploy"}
	original := "private-raw-marker"
	if _, err := db.PutMemory(ctx, ref, store.WriteMemory{Text: "Verify FTS5 before deploying.", Original: &original}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	// Pending jobs survive a process restart.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "read", 500)
			return
		}
		if !strings.Contains(string(body), "Verify FTS5") || strings.Contains(string(body), original) {
			t.Error("model received incorrect evidence")
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Error(err)
			http.Error(w, "decode", 500)
			return
		}
		if payload["tools"] != nil {
			t.Error("summary model was given tools")
		}
		if calls.Add(1) == 2 {
			_, err := db.PutContext(r.Context(), "memora", store.WriteContext{Text: "Manual publication wins."}, store.Condition{})
			if err != nil {
				t.Error(err)
				http.Error(w, "publish", 500)
				return
			}
		}
		content, _ := json.Marshal(`{"action":"replace","text":"Before deployment, verify FTS5.","keys":["deploy"]}`)
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%s}}]}`, content)
	}))
	defer provider.Close()
	model, err := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: provider.URL, Model: "fixture", DisableTools: true})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := New(db, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if err := ready(ctx, worker); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetContext(ctx, "memora")
	if err != nil || got.Text != "Before deployment, verify FTS5." || len(got.References) != 1 {
		t.Fatalf("generated context = %+v, %v", got, err)
	}
	if _, err := db.PutMemory(ctx, ref, store.WriteMemory{Text: "Verify FTS5 and driver settings before deploying."}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	if err := ready(ctx, worker); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale generation published: %v", err)
	}
	got, err = db.GetContext(ctx, "memora")
	if err != nil || got.Text != "Manual publication wins." {
		t.Fatalf("manual context = %+v, %v", got, err)
	}
}

func ready(ctx context.Context, worker *Worker) error {
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		err := worker.Step(wait)
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
