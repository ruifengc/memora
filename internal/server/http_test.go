package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ruifengc/memora/internal/store"
)

func TestSharedContextQueryAndOriginal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memora.db")
	token := "fixture-token"
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewDeveloper(db, token, log, nil)
	request := func(method, path, body, match string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if match != "" {
			r.Header.Set("If-Match", match)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	t.Cleanup(func() { db.Close() })
	pathMemory := "/v1/projects/memora/memories/fts"
	request("GET", "/v1/context?project=memora", "", "", 200)
	request("PUT", "/v1/projects/~/context", `{"text":"Prefer small changes."}`, "", 200)
	input := `{"title":"全文检索的部署检查","text":"部署时检查 FTS5 构建选项。","source":"codex:run-1","original":"lowdensity-unique 原始日志"}`
	m := request("PUT", pathMemory, input, "", 200)
	if other := request("PUT", pathMemory, input, "", 200); other.Header().Get("ETag") != m.Header().Get("ETag") {
		t.Fatal("identical write made a new version")
	}
	request("PUT", "/v1/projects/memora/context", `{"text":"Check FTS5 when deploying.","references":[{"project":"memora","key":"fts"}]}`, "", 200)
	request("PUT", "/v1/projects/other/context", `{"text":"Other project only"}`, "", 200)
	contextView := request("GET", "/v1/context?project=memora", "", "", 200).Body.String()
	if !strings.Contains(contextView, "Prefer small") || !strings.Contains(contextView, "Check FTS5") || strings.Contains(contextView, "Other project") {
		t.Fatalf("wrong startup context: %s", contextView)
	}
	for _, term := range []string{"FTS5", "部署", "全文检", "上次部署时全文检索的构建选项怎么查？"} {
		match := request("POST", "/v1/query", `{"project":"memora","query":"`+term+`"}`, "", 200)
		if !strings.Contains(match.Body.String(), `"key":"fts"`) || strings.Contains(match.Body.String(), "lowdensity-unique") {
			t.Fatalf("unexpected query for %s: %s", term, match.Body.String())
		}
	}
	request("PUT", "/v1/projects/memora/memories/calendar", `{"text":"上次部署需要更新日程。"}`, "", 200)
	question := request("POST", "/v1/query", `{"project":"memora","query":"上次部署时全文检索的构建选项怎么查？","limit":1}`, "", 200)
	if !strings.Contains(question.Body.String(), `"key":"fts"`) {
		t.Fatalf("natural query ranked the distractor first: %s", question.Body.String())
	}
	wordy := request("POST", "/v1/query", `{"query":"note past plan task work details command answer history latest settings advice FTS5","limit":1}`, "", 200)
	if !strings.Contains(wordy.Body.String(), `"key":"fts"`) {
		t.Fatalf("long query ignored its last term: %s", wordy.Body.String())
	}
	empty := request("POST", "/v1/query", `{"query":"lowdensity-unique"}`, "", 200)
	if strings.TrimSpace(empty.Body.String()) != `{"items":[]}` {
		t.Fatalf("indexed original: %s", empty.Body.String())
	}
	if got := request("GET", pathMemory+"/original", "", "", 200).Body.String(); got != "lowdensity-unique 原始日志" {
		t.Fatalf("original: %q", got)
	}
	request("PUT", pathMemory, `{"text":"changed to relational search"}`, m.Header().Get("ETag"), 200)
	request("PUT", pathMemory, `{"text":"stale editor"}`, m.Header().Get("ETag"), 412)
	empty = request("POST", "/v1/query", `{"query":"FTS5"}`, "", 200)
	if strings.TrimSpace(empty.Body.String()) != `{"items":[]}` {
		t.Fatalf("stale index entry: %s", empty.Body.String())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	h = NewDeveloper(db, token, log, nil)
	if got := request("GET", pathMemory, "", "", 200).Body.String(); !strings.Contains(got, "relational search") {
		t.Fatalf("restart lost record: %s", got)
	}
	request("DELETE", pathMemory, "", "", 204)
	request("GET", pathMemory, "", "", 404)
	final := request("GET", "/v1/context?project=memora", "", "", 200)
	var startup store.StartupContext
	if err := json.Unmarshal(final.Body.Bytes(), &startup); err != nil || startup.Global == nil || startup.Project != nil {
		t.Fatalf("deleted source still present or global changed: %s (%v)", final.Body.String(), err)
	}

	unauthenticated := httptest.NewRecorder()
	h.ServeHTTP(unauthenticated, httptest.NewRequest(http.MethodGet, "/v1/context", nil))
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unprotected API: %d", unauthenticated.Code)
	}
}

func TestInvalidBodyAndDanglingReferenceDoNotPublish(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := NewDeveloper(db, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	for _, test := range []struct {
		body string
		want int
	}{
		{`null`, 400},
		{`{}`, 400},
		{`{"text":"existing"}`, 200},
		{`{"text":"dangling","references":[{"key":"missing"}]}`, 400},
		{`{"text":"oversize ` + strings.Repeat("é", 1300) + `"}`, 400},
	} {
		req := httptest.NewRequest("PUT", "/v1/projects/~/context", strings.NewReader(test.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != test.want {
			t.Fatalf("got %d, want %d: %s", w.Code, test.want, w.Body.String())
		}
	}
	got, err := db.GetContext(t.Context(), "")
	if err != nil || got.Text != "existing" {
		t.Fatalf("existing context lost: %+v %v", got, err)
	}
}

func TestPublishTopicWithoutModelAndBrowseItsPages(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "topics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := NewDeveloper(db, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	send := func(method, path string, body []byte, etag string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if etag != "" {
			req.Header.Set("If-Match", etag)
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}

	keys := make([]string, 0, 33)
	for i := range 33 {
		key := fmt.Sprintf("key%02d", i)
		keys = append(keys, key)
		if _, err := db.PutMemory(t.Context(), store.Ref{Project: "memora", Key: key},
			store.WriteMemory{Text: "Workflows and decisions"}, store.Condition{}); err != nil {
			t.Fatal(err)
		}
	}
	draft := store.WriteTopic{Title: "Workflow", Description: "Open for project decisions.", Keys: keys}
	raw, _ := json.Marshal(draft)
	path := "/v1/projects/memora/topics/workflow"
	first := send("PUT", path, raw, "", 200)
	var page store.Topic
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || len(page.Entries) != 32 || page.Next != "key31" {
		t.Fatalf("unexpected first page: %s (%v)", first.Body.String(), err)
	}
	next := send("GET", path+"?after="+page.Next, nil, "", 200)
	page = store.Topic{}
	if err := json.Unmarshal(next.Body.Bytes(), &page); err != nil || len(page.Entries) != 1 || page.Entries[0].Key != "key32" || page.Next != "" {
		t.Fatalf("unexpected last page: %s (%v)", next.Body.String(), err)
	}
	send("PUT", "/v1/projects/~/topics/workflow", raw, "", 400)
	list := send("GET", "/v1/projects/memora/topics", nil, "", 200)
	if !strings.Contains(list.Body.String(), path) {
		t.Fatalf("missing topic in catalog: %s", list.Body.String())
	}
	draft.Keys = []string{}
	empty, _ := json.Marshal(draft)
	send("PUT", path, empty, first.Header().Get("ETag"), 200)
	send("PUT", path, raw, first.Header().Get("ETag"), 412)
	start := send("GET", "/v1/context?project=memora", nil, "", 200)
	if strings.TrimSpace(start.Body.String()) != "{}" {
		t.Fatalf("empty topic is still promoted: %s", start.Body.String())
	}
}

func TestColdStartDiscoversProjectsWithoutKnowingCurrentScope(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "projects.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := range 51 {
		key := fmt.Sprintf("work-%02d", i)
		_, err := db.PutMemory(ctx, store.Ref{Project: key, Key: "build"}, store.WriteMemory{Text: "Project-specific evidence"}, store.Condition{})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.PutContext(ctx, "preferences", store.WriteContext{Text: "Context-only project"}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutContext(ctx, "", store.WriteContext{Text: "Global preference"}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutTopic(ctx, store.Ref{Project: "work-00", Key: "sqlite"}, store.WriteTopic{
		Title: "SQLite search", Description: "Search and indexing", Keys: []string{"build"},
	}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	api := New(db, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	read := func(path string, target any) {
		t.Helper()
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), target); err != nil {
			t.Fatal(err)
		}
	}
	var initial store.StartupContext
	read("/v1/context", &initial)
	if initial.Global == nil || initial.Project != nil || len(initial.Projects) != 32 || initial.ProjectCount != 52 ||
		initial.Next != "/v1/context?after=work-30" || initial.Projects[0].Key != "preferences" ||
		initial.Projects[0].Synopsis != "Context-only project" || !strings.Contains(initial.Markdown, "of 52 projects") {
		t.Fatalf("unexpected discovery context: %+v", initial)
	}
	route := initial.Projects[1]
	if len(route.TopicTitles) != 1 || route.TopicTitles[0] != "SQLite search" ||
		!strings.Contains(initial.Markdown, route.ContextPath) || strings.Contains(initial.Markdown, "Project-specific evidence") {
		t.Fatalf("missing or unbounded route: %+v", initial)
	}
	var selected store.StartupContext
	read(route.ContextPath, &selected)
	if len(selected.Projects) != 0 || len(selected.Topics) != 1 || selected.Topics[0].Key != "sqlite" {
		t.Fatalf("opening route did not yield a focused context: %+v", selected)
	}
	var last store.StartupContext
	read(initial.Next, &last)
	if len(last.Projects) != 20 || last.Next != "" || last.Projects[19].Key != "work-50" {
		t.Fatalf("unexpected final discovery page: %+v", last)
	}
	read(selected.Topics[0].Path, &store.Topic{})
}

func TestRelationEndpointsNavigateAcrossProjects(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "relations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := NewDeveloper(db, "", slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	call := func(method, path, body, tag string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if tag != "" {
			req.Header.Set("If-Match", tag)
		}
		out := httptest.NewRecorder()
		api.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, out.Code, out.Body.String())
		}
		return out
	}
	first := "/v1/projects/a/memories/decision"
	second := "/v1/projects/b/memories/evidence"
	call("PUT", first, `{"text":"Current choice"}`, "", 200)
	call("PUT", second, `{"text":"Supporting evidence"}`, "", 200)
	for i := range 3 {
		call("PUT", fmt.Sprintf("/v1/projects/a/topics/topic-%d", i), `{"title":"Topic","keys":["decision"]}`, "", 200)
	}
	page := call("GET", "/v1/projects/a/topics?limit=2", "", "", 200)
	var topics store.TopicPage
	if err := json.Unmarshal(page.Body.Bytes(), &topics); err != nil || len(topics.Items) != 2 || topics.Next == "" {
		t.Fatalf("topic page: %s %v", page.Body.String(), err)
	}
	last := call("GET", "/v1/projects/a/topics?after="+topics.Next+"&limit=2", "", "", 200)
	topics = store.TopicPage{}
	if err := json.Unmarshal(last.Body.Bytes(), &topics); err != nil || len(topics.Items) != 1 || topics.Next != "" {
		t.Fatalf("last topic page: %s %v", last.Body.String(), err)
	}
	call("GET", "/v1/projects/a/topics?limit=0", "", "", 400)
	empty := call("GET", first+"/relations", "", "", 200)
	linked := call("PUT", first+"/relations", `{"items":[{"type":"supports","target":{"project":"b","key":"evidence"}}]}`, empty.Header().Get("ETag"), 200)
	call("PUT", first+"/relations", `{"items":[]}`, empty.Header().Get("ETag"), 412)
	related := call("GET", second+"?include=related", "", "", 200)
	if !strings.Contains(related.Body.String(), `"direction":"incoming"`) || !strings.Contains(related.Body.String(), first) {
		t.Fatalf("missing incoming relation: %s", related.Body.String())
	}
	call("GET", first+"?include=related&after=invalid", "", "", 400)
	call("PUT", first+"/relations", `{"items":[]}`, linked.Header().Get("ETag"), 200)
}

func TestStartupShowsSmallCompleteProjectDirectory(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "directory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := range 10 {
		project := fmt.Sprintf("project-%02d", i)
		if _, err := db.PutMemory(t.Context(), store.Ref{Project: project, Key: "note"}, store.WriteMemory{Text: "A useful note."}, store.Condition{}); err != nil {
			t.Fatal(err)
		}
	}
	startup, err := db.Startup(t.Context(), "", "")
	if err != nil || startup.ProjectCount != 10 || len(startup.Projects) != 10 || !strings.Contains(startup.Markdown, "Showing 10 of 10 projects") {
		t.Fatalf("incomplete directory: %+v %v", startup, err)
	}
	for _, item := range startup.Projects {
		if !strings.Contains(startup.Markdown, item.ContextPath) {
			t.Fatalf("missing project route %s", item.ContextPath)
		}
	}
}

// Any model call during a status probe would panic on the embedded nil interface.
type idleOrganizer struct{ Organizer }

func TestServiceStatus(t *testing.T) {
	for _, tc := range []struct {
		organizer  Organizer
		configured bool
	}{{nil, false}, {idleOrganizer{}, true}} {
		h := New(nil, "secret", slog.Default(), tc.organizer)
		r := httptest.NewRequest("GET", "/v1/status", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("unauthenticated status: %d", w.Code)
		}
		r.Header.Set("Authorization", "Bearer secret")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var status map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || len(status) != 2 || status["service"] != "memora" || status["llm_configured"] != tc.configured {
			t.Fatalf("unexpected status: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestDefaultAndDeveloperSurface(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "surface.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	basic := New(db, "", slog.Default(), nil)
	dev := NewDeveloper(db, "", slog.Default(), nil)
	call := func(h http.Handler, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	const global = "/v1/projects/~/memories/item"
	const topic = "/v1/projects/~/topics/t"
	const local = "/v1/projects/local/memories/item"
	for _, path := range []string{"/healthz", "/v1/projects", "/v1/memories/item", "/v1/topics/t", "/v1/context/global", local + "/revisions", local + "/observations", local + "/related"} {
		call(dev, "GET", path, "", 404)
	}
	call(basic, "GET", "/v1/context?project=a&after=b", "", 400)
	call(basic, "POST", "/v1/remember", `{"text":"test"}`, 503)
	call(basic, "PUT", global, `{"text":"before","original":"private"}`, 200)
	call(basic, "PUT", local, `{"text":"project"}`, 200)
	call(basic, "PUT", global, `{"text":"after","original":"private"}`, 200)
	for _, path := range []string{global + "/relations", global + "/original", "/v1/observations/id", "/v1/observations/id/original"} {
		call(basic, "GET", path, "", 404)
	}
	for _, path := range []string{global + "/relations", "/v1/projects/~/context"} {
		call(basic, "PUT", path, "{}", 404)
	}
	call(basic, "DELETE", "/v1/observations/id", "", 404)
	call(basic, "POST", topic+"/dream", "", 503)
	call(basic, "GET", "/v1/projects/~/topics", "", 200)
	call(basic, "PUT", topic, "{}", 405)
	call(dev, "PUT", topic, `{"title":"Personal","keys":["item"]}`, 200)
	if w := call(basic, "GET", topic, "", 200); !strings.Contains(w.Body.String(), global) {
		t.Fatalf("unusable personal topic: %s", w.Body)
	}
	call(dev, "GET", global+"/original", "", 200)
	call(basic, "GET", global+"?include=history", "", 400)
	for _, q := range []string{"?include=history,history", "?include=sources,history&after=1", "?include=history&version=x", "?include=bad", "?after=1", "?version=x&version=y"} {
		call(dev, "GET", global+q, "", 400)
	}
	w := call(dev, "GET", global+"?include=related,sources,history", "", 200)
	var details store.MemoryDetails
	if err := json.Unmarshal(w.Body.Bytes(), &details); err != nil || details.History == nil || len(details.History.Items) != 1 || details.Related == nil || details.Sources == nil || details.Text != "after" || w.Header().Get("ETag") != "" || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("unexpected expanded memory: %s", w.Body)
	}
	prior := details.History.Items[0].Path
	call(basic, "GET", prior, "", 400)
	if w := call(dev, "GET", prior, "", 200); !strings.Contains(w.Body.String(), "before") {
		t.Fatal(w.Body.String())
	}
	call(dev, "DELETE", prior, "", 400)
	call(basic, "GET", global, "", 200)
	call(basic, "DELETE", global, "", 204)
	if w := call(basic, "GET", local, "", 200); !strings.Contains(w.Body.String(), local) {
		t.Fatal(w.Body.String())
	}
}
