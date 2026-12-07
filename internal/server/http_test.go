package server

import (
	"context"
	"encoding/json"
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
	h := New(db, token, log)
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
	request("PUT", "/v1/context/global", `{"text":"Prefer small changes."}`, "", 200)
	input := `{"title":"全文检索的部署检查","text":"部署时检查 FTS5 构建选项。","source":"codex:run-1","original":"lowdensity-unique 原始日志"}`
	m := request("PUT", pathMemory, input, "", 200)
	if other := request("PUT", pathMemory, input, "", 200); other.Header().Get("ETag") != m.Header().Get("ETag") {
		t.Fatal("identical write made a new version")
	}
	request("PUT", "/v1/context/projects/memora", `{"text":"Check FTS5 when deploying.","references":[{"project":"memora","key":"fts"}]}`, "", 200)
	request("PUT", "/v1/context/projects/other", `{"text":"Other project only"}`, "", 200)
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
	h = New(db, token, log)
	if got := request("GET", pathMemory, "", "", 200).Body.String(); !strings.Contains(got, "relational search") {
		t.Fatalf("restart lost record: %s", got)
	}
	request("DELETE", pathMemory, "", "", 204)
	request("GET", pathMemory, "", "", 404)
	request("GET", "/v1/context/projects/memora", "", "", 404)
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
	api := New(db, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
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
		req := httptest.NewRequest("PUT", "/v1/context/global", strings.NewReader(test.body))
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
