package summary

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ruifengc/aether-go/adapters"
	"github.com/ruifengc/memora/internal/server"
	"github.com/ruifengc/memora/internal/store"
)

func TestRememberNavigatesIndexAndIntegratesWithEvidence(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "remember.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ref := store.Ref{Project: "alpha", Key: "decoder"}
	oldText := "AardvarkCodec is legacy; earlier decoder used it."
	if _, err := db.PutMemory(ctx, ref, store.WriteMemory{Title: "Codec choices", Text: oldText}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutTopic(ctx, store.Ref{Project: "alpha", Key: "codecs"}, store.WriteTopic{
		Title: "Codec choices", Description: "Audio compression history", Keys: []string{"decoder"},
	}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	// The matching memory is neither recent nor a lexical match for the input.
	for i := range 12 {
		if _, err := db.PutMemory(ctx, store.Ref{Project: "alpha", Key: fmt.Sprintf("unrelated-%02d", i)},
			store.WriteMemory{Text: "Unrelated item."}, store.Condition{}); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "private-original-marker") {
			t.Error("the model received the original")
		}
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &request); err != nil || len(request.Messages) < 2 {
			t.Errorf("invalid provider request: %v", err)
			http.Error(w, "bad request", 500)
			return
		}
		var state struct {
			Context struct {
				Messages []struct {
					Content json.RawMessage `json:"content"`
				} `json:"messages"`
			} `json:"context"`
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &state); err != nil || len(state.Context.Messages) == 0 {
			t.Errorf("invalid model state: %v", err)
			http.Error(w, "bad state", 500)
			return
		}
		var task struct {
			Task   string              `json:"task"`
			Draft  store.RememberDraft `json:"draft"`
			Memory store.Memory        `json:"memory"`
		}
		if err := json.Unmarshal(state.Context.Messages[len(state.Context.Messages)-1].Content, &task); err != nil {
			t.Errorf("invalid task: %v", err)
			http.Error(w, "bad task", 500)
			return
		}
		calls.Add(1)
		var answer any
		switch task.Task {
		case "remember_select":
			switch len(task.Draft.Browsed) {
			case 0:
				for _, candidate := range task.Draft.Candidates {
					if candidate.Ref == ref {
						t.Error("fixture unexpectedly found the memory lexically")
					}
				}
				answer = map[string]any{"action": "browse", "project": "alpha"}
			case 1:
				answer = map[string]any{"action": "browse", "project": "alpha", "topic": "codecs"}
			default:
				found := false
				for _, candidate := range task.Draft.Candidates {
					found = found || candidate.Ref == ref
				}
				if !found {
					t.Error("topic browsing did not expose the candidate")
				}
				answer = map[string]any{"action": "inspect", "target": ref}
			}
		case "remember_inspect":
			if task.Memory.Ref != ref || task.Memory.Text != oldText {
				t.Errorf("model did not receive the complete candidate: %+v", task.Memory)
			}
			answer = map[string]any{"action": "update", "title": "Codec choices",
				"text": "ZebraMux replaced AardvarkCodec; the earlier decoder used AardvarkCodec."}
		default:
			t.Errorf("unexpected task %q", task.Task)
			http.Error(w, "unexpected task", 500)
			return
		}
		answerJSON, _ := json.Marshal(answer)
		content, _ := json.Marshal(string(answerJSON))
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%s}}]}`, content)
	}))
	defer provider.Close()
	model, err := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: provider.URL, Model: "fixture", DisableTools: true})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	worker, err := New(db, model, log)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	api := server.New(db, "", log, worker)
	body := []byte(`{"id":"event-1","agent":"codex","session":"s1","project":"alpha","text":"ZebraMux replaced prior format on Tuesday.","source":"codex:s1","original":"private-original-marker"}`)
	call := func(body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/remember", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		api.ServeHTTP(out, req)
		return out
	}
	response := call(body)
	if response.Code != 200 {
		t.Fatalf("remember: %d %s", response.Code, response.Body.String())
	}
	var result store.RememberResult
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Action != "updated" || result.Memory == nil || result.Memory.Ref != ref {
		t.Fatalf("unexpected result: %s %v", response.Body.String(), err)
	}
	if result.Memory.Path != "/v1/projects/alpha/memories/decoder" || result.Memory.RelatedPath != result.Memory.Path+"/related" ||
		result.Memory.SourcesPath != result.Memory.Path+"/observations" || result.Memory.HistoryPath != result.Memory.Path+"/revisions" {
		t.Fatalf("memory is missing navigation paths: %+v", result.Memory)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected two navigations, a selection and an inspection; got %d model calls", calls.Load())
	}
	if replay := call(body); replay.Code != 200 || calls.Load() != 4 {
		t.Fatalf("replay was not idempotent: %d %s, calls %d", replay.Code, replay.Body.String(), calls.Load())
	}
	raw, err := db.ObservationOriginal(ctx, "event-1")
	if err != nil || raw != "private-original-marker" {
		t.Fatalf("original = %q %v", raw, err)
	}
}
