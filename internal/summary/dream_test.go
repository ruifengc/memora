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
	"testing"

	"github.com/ruifengc/aether-go/adapters"
	"github.com/ruifengc/memora/internal/server"
	"github.com/ruifengc/memora/internal/store"
)

func TestDreamPreviewPublishAndInvalidate(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "memora.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw := "source-transcript-marker"
	put := func(key, text string) {
		t.Helper()
		_, err := db.PutMemory(ctx, store.Ref{Project: "test", Key: key}, store.WriteMemory{
			Title: "Build note", Text: text, Original: &raw,
		}, store.Condition{})
		if err != nil {
			t.Fatal(err)
		}
	}
	put("old", "Earlier attempts used make publish.")
	put("current", "Use make release for production.")
	topic := store.Ref{Project: "test", Key: "release"}
	_, err = db.PutTopic(ctx, topic, store.WriteTopic{
		Title: "Release", Description: "Release and verification", Keys: []string{"old", "current"},
	}, store.Condition{})
	if err != nil {
		t.Fatal(err)
	}

	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		if strings.Contains(string(body), raw) || !strings.Contains(string(body), "synthesize_topic") ||
			!strings.Contains(string(body), "make publish") {
			t.Error("Dream did not get the distilled topic evidence, or received a raw transcript")
		}
		var input map[string]any
		if err := json.Unmarshal(body, &input); err != nil || input["tools"] != nil {
			t.Error("Dream must use a tool-free model request")
		}
		text := "Use make release for production."
		if strings.Contains(string(body), "make ship") {
			text = "Use make ship for production."
		}
		answer, _ := json.Marshal(map[string]any{"action": "replace", "text": text, "keys": []string{"current"}})
		content, _ := json.Marshal(string(answer))
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%s}}]}`, content)
	}))
	defer modelServer.Close()
	model, err := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: modelServer.URL, Model: "fixture", DisableTools: true})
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
	call := func(method, suffix string, body []byte, tag string, status int) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, api.URL+"/v1/projects/test/topics/release"+suffix, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if tag != "" {
			req.Header.Set("If-Match", tag)
		}
		resp, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s: %d %s (%v)", method, suffix, resp.StatusCode, data, err)
		}
		return resp, data
	}
	preview := func() (string, []byte) {
		t.Helper()
		resp, data := call("POST", "/dream", nil, "", 200)
		var result struct {
			Proposal *store.WriteSynthesis `json:"proposal"`
		}
		if err := json.Unmarshal(data, &result); err != nil || result.Proposal == nil || len(result.Proposal.References) != 1 {
			t.Fatalf("missing proposal or evidence: %s (%v)", data, err)
		}
		raw, _ := json.Marshal(result.Proposal)
		return resp.Header.Get("ETag"), raw
	}

	tag, candidate := preview()
	_, before := call("GET", "", nil, "", 200)
	if strings.Contains(string(before), `"synthesis"`) {
		t.Fatal("preview changed the published topic")
	}
	call("PUT", "/synthesis", candidate, "", 428)
	put("current", "Use make ship for production.")
	call("PUT", "/synthesis", candidate, tag, 412)

	tag, candidate = preview()
	call("PUT", "/synthesis", []byte(`{"text":"Unfounded","references":[{"key":"missing","version":"not-a-version"}]}`), tag, 412)
	_, published := call("PUT", "/synthesis", candidate, tag, 200)
	var got store.Topic
	if err := json.Unmarshal(published, &got); err != nil || got.Synthesis == nil ||
		got.Synthesis.Text != "Use make ship for production." || len(got.Entries) != 2 {
		t.Fatalf("unexpected published topic: %s (%v)", published, err)
	}
	_, current := call("GET", "", nil, "", 200)
	if !strings.Contains(string(current), `"synthesis"`) {
		t.Fatalf("topic GET omitted synthesis: %s", current)
	}
	if err := db.DeleteMemory(ctx, store.Ref{Project: "test", Key: "current"}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	_, after := call("GET", "", nil, "", 200)
	got = store.Topic{}
	if err := json.Unmarshal(after, &got); err != nil || got.Synthesis != nil || len(got.Entries) != 1 || got.Entries[0].Key != "old" {
		t.Fatalf("deleting evidence affected the remaining directory or left stale synthesis: %s (%v)", after, err)
	}
}
