package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/ruifengc/memora/internal/store"
)

type Organizer interface {
	Dream(context.Context, store.TopicDraft) (*store.WriteSynthesis, error)
	Remember(context.Context, store.RememberInput) (store.RememberResult, error)
}

type API struct {
	store     *store.Store
	log       *slog.Logger
	organizer Organizer
}

func New(db *store.Store, token string, logger *slog.Logger, organizer Organizer) http.Handler {
	api := API{store: db, log: logger, organizer: organizer}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusOK, map[string]any{"service": "memora", "llm_configured": organizer != nil})
	})
	for _, prefix := range []string{"/v1", "/v1/projects/{project}"} {
		resource := prefix + "/memories/{key}"
		mux.HandleFunc("PUT "+resource, api.putMemory)
		mux.HandleFunc("GET "+resource, api.getMemory)
		mux.HandleFunc("DELETE "+resource, api.deleteMemory)
		mux.HandleFunc("GET "+resource+"/original", api.original)
		mux.HandleFunc("GET "+resource+"/relations", api.relations)
		mux.HandleFunc("PUT "+resource+"/relations", api.putRelations)
		mux.HandleFunc("GET "+resource+"/related", api.related)
		mux.HandleFunc("GET "+resource+"/observations", api.memoryObservations)
		mux.HandleFunc("GET "+resource+"/revisions", api.revisions)
		mux.HandleFunc("GET "+resource+"/revisions/{version}", api.revision)
		mux.HandleFunc("GET "+prefix+"/topics", api.listTopics)
		mux.HandleFunc("GET "+prefix+"/topics/{key}", api.getTopic)
		mux.HandleFunc("PUT "+prefix+"/topics/{key}", api.putTopic)
		mux.HandleFunc("POST "+prefix+"/topics/{key}/dream", api.dreamTopic)
		mux.HandleFunc("PUT "+prefix+"/topics/{key}/synthesis", api.putSynthesis)
	}
	mux.HandleFunc("POST /v1/query", api.query)
	mux.HandleFunc("POST /v1/remember", api.remember)
	mux.HandleFunc("GET /v1/observations/{id}", api.observation)
	mux.HandleFunc("DELETE /v1/observations/{id}", api.deleteObservation)
	mux.HandleFunc("GET /v1/observations/{id}/original", api.observationOriginal)
	mux.HandleFunc("GET /v1/context", api.startup)
	mux.HandleFunc("GET "+store.ProjectIndexPath, api.listProjects)
	for _, scope := range []string{"/v1/context/global", "/v1/context/projects/{project}"} {
		mux.HandleFunc("GET "+scope, api.getContext)
		mux.HandleFunc("PUT "+scope, api.putContext)
	}
	if token == "" {
		return mux
	}
	expected := sha256.Sum256([]byte("Bearer " + token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			reply(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func ref(r *http.Request) store.Ref {
	return store.Ref{Project: r.PathValue("project"), Key: r.PathValue("key")}
}
func (a API) putMemory(w http.ResponseWriter, r *http.Request) {
	var input store.WriteMemory
	if !decode(w, r, 6*store.OriginalBytes, &input) {
		return
	}
	condition, err := condition(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	item, err := a.store.PutMemory(r.Context(), ref(r), input, condition)
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, item.Version, item)
}

func (a API) getMemory(w http.ResponseWriter, r *http.Request) {
	item, err := a.store.GetMemory(r.Context(), ref(r))
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, item.Version, item)
}

func (a API) deleteMemory(w http.ResponseWriter, r *http.Request) {
	condition, err := condition(r)
	if err == nil {
		err = a.store.DeleteMemory(r.Context(), ref(r), condition)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) original(w http.ResponseWriter, r *http.Request) {
	content, err := a.store.GetOriginal(r.Context(), ref(r))
	if err != nil {
		a.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, content)
}

func (a API) relations(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.Relations(r.Context(), ref(r))
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, out.Version, out)
}

func (a API) putRelations(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Items *[]store.Relation `json:"items"`
	}
	if !decode(w, r, 64<<10, &input) {
		return
	}
	if input.Items == nil {
		a.fail(w, fmt.Errorf("%w: items is required", store.ErrInvalid))
		return
	}
	match, err := condition(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	out, err := a.store.PutRelations(r.Context(), ref(r), *input.Items, match)
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, out.Version, out)
}

func (a API) related(w http.ResponseWriter, r *http.Request) {
	var after int64
	var err error
	if value := r.URL.Query().Get("after"); value != "" {
		after, err = strconv.ParseInt(value, 10, 64)
	}
	if err != nil || after < 0 {
		a.fail(w, store.ErrInvalid)
		return
	}
	out, err := a.store.Related(r.Context(), ref(r), after)
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) remember(w http.ResponseWriter, r *http.Request) {
	var input store.RememberInput
	if !decode(w, r, 6*store.OriginalBytes, &input) {
		return
	}
	if a.organizer == nil {
		reply(w, http.StatusServiceUnavailable, map[string]string{"error": "no model configured"})
		return
	}
	out, err := a.organizer.Remember(r.Context(), input)
	if err != nil {
		if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrNotFound) {
			a.fail(w, err)
			return
		}
		a.log.Warn("memory integration failed", "type", fmt.Sprintf("%T", err))
		reply(w, http.StatusBadGateway, map[string]string{"error": "memory model could not integrate the input"})
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) observation(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.Observation(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) observationOriginal(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.ObservationOriginal(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, out)
}

func (a API) deleteObservation(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteObservation(r.Context(), r.PathValue("id")); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a API) memoryObservations(w http.ResponseWriter, r *http.Request) {
	var after int64
	var err error
	if value := r.URL.Query().Get("after"); value != "" {
		after, err = strconv.ParseInt(value, 10, 64)
	}
	if err != nil || after < 0 {
		a.fail(w, store.ErrInvalid)
		return
	}
	out, err := a.store.MemoryObservations(r.Context(), ref(r), after)
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) revisions(w http.ResponseWriter, r *http.Request) {
	var after int64
	var err error
	if value := r.URL.Query().Get("after"); value != "" {
		after, err = strconv.ParseInt(value, 10, 64)
	}
	if err != nil || after < 0 {
		a.fail(w, store.ErrInvalid)
		return
	}
	out, err := a.store.Revisions(r.Context(), ref(r), after)
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) revision(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.Revision(r.Context(), ref(r), r.PathValue("version"))
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) query(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Project *string `json:"project"`
		Query   string  `json:"query"`
		Limit   int     `json:"limit"`
	}
	if !decode(w, r, 4096, &input) {
		return
	}
	if input.Limit == 0 {
		input.Limit = 10
	}
	res, err := a.store.Search(r.Context(), input.Project, input.Query, input.Limit)
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"items": res})
}

func (a API) listTopics(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("limit") || r.URL.Query().Has("after") {
		limit := 32
		if raw := r.URL.Query().Get("limit"); raw != "" {
			var err error
			limit, err = strconv.Atoi(raw)
			if err != nil {
				a.fail(w, store.ErrInvalid)
				return
			}
		}
		page, err := a.store.TopicsPage(r.Context(), r.PathValue("project"), r.URL.Query().Get("after"), limit)
		if err != nil {
			a.fail(w, err)
			return
		}
		reply(w, http.StatusOK, page)
		return
	}
	topics, err := a.store.ListTopics(r.Context(), r.PathValue("project"))
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"items": topics})
}

func (a API) getTopic(w http.ResponseWriter, r *http.Request) {
	topic, err := a.store.GetTopic(r.Context(), ref(r), r.URL.Query().Get("after"))
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, topic.Version, topic)
}

func (a API) putTopic(w http.ResponseWriter, r *http.Request) {
	var input store.WriteTopic
	if !decode(w, r, 24<<10, &input) {
		return
	}
	match, err := condition(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	topic, err := a.store.PutTopic(r.Context(), ref(r), input, match)
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, topic.Version, topic)
}

func (a API) dreamTopic(w http.ResponseWriter, r *http.Request) {
	if a.organizer == nil {
		reply(w, http.StatusServiceUnavailable, map[string]string{"error": "no model configured"})
		return
	}
	match, err := condition(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	draft, err := a.store.DraftTopic(r.Context(), ref(r), match)
	if err != nil {
		a.fail(w, err)
		return
	}
	proposal, err := a.organizer.Dream(r.Context(), draft)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		reply(w, status, map[string]string{"error": "topic Dream could not produce a proposal"})
		return
	}
	result := struct {
		Version  string                `json:"version"`
		Proposal *store.WriteSynthesis `json:"proposal,omitempty"`
	}{draft.Topic.Version, proposal}
	versioned(w, draft.Topic.Version, result)
}

func (a API) putSynthesis(w http.ResponseWriter, r *http.Request) {
	match, err := condition(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	if match.Match == "" || match.Match == "*" {
		reply(w, http.StatusPreconditionRequired, map[string]string{"error": "If-Match must contain the topic ETag"})
		return
	}
	var input store.WriteSynthesis
	if !decode(w, r, 48<<10, &input) {
		return
	}
	topic, err := a.store.PublishSynthesis(r.Context(), ref(r), input, match.Match)
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, topic.Version, topic)
}

func (a API) listProjects(w http.ResponseWriter, r *http.Request) {
	page, err := a.store.Projects(r.Context(), r.URL.Query().Get("after"))
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, page)
}

func (a API) startup(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.Startup(r.Context(), r.URL.Query().Get("project"))
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, http.StatusOK, out)
}

func (a API) getContext(w http.ResponseWriter, r *http.Request) {
	out, err := a.store.GetContext(r.Context(), r.PathValue("project"))
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, out.Version, out)
}

func (a API) putContext(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Text       *string     `json:"text"`
		References []store.Ref `json:"references,omitempty"`
	}
	if !decode(w, r, 48<<10, &input) {
		return
	}
	if input.Text == nil {
		a.fail(w, fmt.Errorf("%w: text is required", store.ErrInvalid))
		return
	}
	match, err := condition(r)
	if err != nil {
		a.fail(w, err)
		return
	}
	content := store.WriteContext{Text: *input.Text, References: input.References}
	out, err := a.store.PutContext(r.Context(), r.PathValue("project"), content, match)
	if err != nil {
		a.fail(w, err)
		return
	}
	versioned(w, out.Version, out)
}

func versioned(w http.ResponseWriter, version string, value any) {
	w.Header().Set("ETag", fmt.Sprintf("%q", version))
	reply(w, http.StatusOK, value)
}

func condition(r *http.Request) (store.Condition, error) {
	match := r.Header.Get("If-Match")
	unless := r.Header.Get("If-None-Match")
	invalid := fmt.Errorf("%w: use one strong If-Match ETag or If-None-Match: *", store.ErrInvalid)
	if unless != "" {
		if match != "" || unless != "*" {
			return store.Condition{}, invalid
		}
		return store.Condition{CreateOnly: true}, nil
	}
	switch match {
	case "", "*":
		return store.Condition{Match: match}, nil
	default:
		if len(match) != 34 || match[0] != '"' || match[len(match)-1] != '"' {
			return store.Condition{}, invalid
		}
		for _, c := range match[1 : len(match)-1] {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return store.Condition{}, invalid
			}
		}
		return store.Condition{Match: match[1 : len(match)-1]}, nil
	}
}

func decode[T any](w http.ResponseWriter, r *http.Request, limit int64, dst *T) bool {
	content, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if content != "application/json" {
		reply(w, http.StatusUnsupportedMediaType, map[string]string{"error": "application/json required"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(&dst)
	if err == nil && dst != nil {
		if err = d.Decode(new(any)); errors.Is(err, io.EOF) {
			return true
		}
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		reply(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large"})
	} else {
		reply(w, http.StatusBadRequest, map[string]string{"error": "expected one valid JSON object"})
	}
	return false
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func (a API) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrInvalid):
		reply(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, store.ErrNotFound):
		reply(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, store.ErrConflict):
		reply(w, http.StatusPreconditionFailed, map[string]string{"error": "version has changed"})
	default:
		a.log.Error("storage operation failed", "type", fmt.Sprintf("%T", err))
		reply(w, http.StatusInternalServerError, map[string]string{"error": "storage operation failed"})
	}
}
