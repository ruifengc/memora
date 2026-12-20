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
	"github.com/ruifengc/memora/internal/server"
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

func TestOrganizerKeepsStableContextAndRoutesCorrectedProjectMemory(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "memora.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ref := store.Ref{Project: "memora", Key: "deployment"}
	raw := "artifact-marker-private"
	var modelCalls atomic.Int32
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		if strings.Contains(string(body), raw) {
			t.Error("the organizer received archived source bytes")
		}
		var request struct {
			Messages []struct{ Content string }
		}
		if err := json.Unmarshal(body, &request); err != nil || len(request.Messages) != 2 {
			t.Errorf("bad Aether request: %v", err)
			w.WriteHeader(500)
			return
		}
		var state struct {
			Context struct {
				Messages []struct {
					Content struct {
						Changes    []store.Change
						Supporting []store.Change
						Topics     []store.TopicLink
					}
				}
			}
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &state); err != nil || len(state.Context.Messages) != 1 {
			t.Errorf("bad organizer input: %v", err)
			w.WriteHeader(500)
			return
		}
		payload := state.Context.Messages[0].Content
		var answer string
		switch modelCalls.Add(1) {
		case 1:
			if len(payload.Changes) != 1 || payload.Changes[0].Key != "deployment" {
				t.Errorf("unexpected first batch: %+v", payload)
			}
			answer = `{"action":"replace","text":"Run make deploy.","keys":["deployment"],"topics":[{"key":"release","title":"Release","description":"Release workflow and troubleshooting","keys":["deployment"]}]}`
		case 2:
			if len(payload.Changes) != 1 || payload.Changes[0].Key != "debug" ||
				len(payload.Supporting) != 1 || payload.Supporting[0].Key != "deployment" || len(payload.Topics) != 1 {
				t.Errorf("organizer lost existing topic or sent the wrong delta: %+v", payload)
			}
			answer = `{"action":"keep","topics":[{"key":"release","title":"Release","description":"Release workflow and troubleshooting","keys":["debug"]}]}`
		case 3:
			if len(payload.Changes) != 1 || payload.Changes[0].Key != "deployment" ||
				!strings.Contains(payload.Changes[0].Text, "make release") {
				t.Errorf("correction missing: %+v", payload)
			}
			answer = `{"action":"replace","text":"Run make release.","keys":["deployment"]}`
		default:
			t.Error("reprocessed a completed change")
			w.WriteHeader(500)
			return
		}
		content, _ := json.Marshal(answer)
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%s}}]}`, content)
	}))
	defer modelServer.Close()
	model, err := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: modelServer.URL, Model: "organizer-test", DisableTools: true})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	worker, err := New(db, model, log)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	api := httptest.NewServer(server.NewDeveloper(db, "", log, worker))
	defer api.Close()
	call := func(method, path, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, api.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s returned %d: %s (%v)", method, path, resp.StatusCode, data, err)
		}
		return data
	}
	read := func(path string, dst any) {
		t.Helper()
		if err := json.Unmarshal(call("GET", path, "", 200), dst); err != nil {
			t.Fatal(err)
		}
	}
	memoryURL := "/v1/projects/memora/memories/" + ref.Key
	contextURL := "/v1/context?project=memora"
	call("PUT", memoryURL, `{"title":"Deployment","text":"Run make deploy.","original":"`+raw+`"}`, 200)
	if err := ready(ctx, worker); err != nil {
		t.Fatal(err)
	}
	var first store.StartupContext
	read(contextURL, &first)
	if first.Project == nil || len(first.Topics) != 1 ||
		!strings.Contains(first.Markdown, first.Topics[0].Path) || !strings.Contains(first.Markdown, "make deploy") {
		t.Fatalf("startup lacks a usable route: %+v", first)
	}

	call("PUT", "/v1/projects/memora/memories/debug", `{"title":"Deployment debug","text":"Check logs when a deployment fails."}`, 200)
	if err := ready(ctx, worker); err != nil {
		t.Fatal(err)
	}
	var second store.StartupContext
	read(contextURL, &second)
	if second.Project == nil || second.Project.Version != first.Project.Version {
		t.Fatalf("routine evidence changed injected summary: %+v", second)
	}
	var topic store.Topic
	read(first.Topics[0].Path, &topic)
	if len(topic.Entries) != 2 || topic.Entries[1].Key != "deployment" || strings.Contains(topic.Entries[1].Excerpt, raw) {
		t.Fatalf("unexpected browse result: %+v", topic)
	}

	call("PUT", memoryURL, `{"title":"Deployment","text":"Run make release.","original":"`+raw+`"}`, 200)
	var during store.StartupContext
	read(contextURL, &during)
	if during.Project != nil || strings.Contains(during.Markdown, "make deploy") {
		t.Fatalf("stale summary was still injectable: %+v", during)
	}
	if err := ready(ctx, worker); err != nil {
		t.Fatal(err)
	}
	var corrected store.StartupContext
	read(contextURL, &corrected)
	if corrected.Project == nil || corrected.Project.Version == first.Project.Version || !strings.Contains(corrected.Markdown, "make release") {
		t.Fatalf("correction did not reach startup context: %+v", corrected)
	}
	read(first.Topics[0].Path, &topic)
	if len(topic.Entries) != 2 || topic.Entries[1].Excerpt != "Run make release." {
		t.Fatalf("topic points to a stale entry: %+v", topic)
	}
	if got := string(call("GET", memoryURL+"/original", "", 200)); got != raw {
		t.Fatalf("source retrieval = %q", got)
	}
	call("DELETE", memoryURL, "", 204)
	read(first.Topics[0].Path, &topic)
	if len(topic.Entries) != 1 || topic.Entries[0].Key != "debug" {
		t.Fatalf("deleted member remains in topic: %+v", topic)
	}
}

func TestReviewBatch(t *testing.T) {
	ctx := t.Context()
	db, e := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "obsolete-example") || strings.Contains(string(body), "secret-marker") {
			t.Error("unexpected evidence")
		}
		content, _ := json.Marshal(`{"changes":[{"key":"example","action":"archive","reason":"temporary"}]}`)
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%s}}]}`, content)
	}))
	defer provider.Close()
	model, e := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: provider.URL, Model: "fixture", DisableTools: true})
	if e != nil {
		t.Fatal(e)
	}
	worker, e := New(db, model, slog.Default())
	if e != nil {
		t.Fatal(e)
	}
	defer worker.Close()
	secret := "secret-marker"
	_, e = db.PutMemory(ctx, store.Ref{Key: "example"}, store.WriteMemory{Text: "obsolete-example", Original: &secret}, store.Condition{})
	if e != nil {
		t.Fatal(e)
	}
	j, e := db.StartDream(ctx, store.DreamRequest{})
	if e != nil {
		t.Fatal(e)
	}
	worker.reviewBatch(ctx)
	j, e = db.Dream(ctx, j.ID)
	if e != nil || j.State != "ready" || len(j.Changes) != 1 {
		t.Fatal(j, e)
	}
}
