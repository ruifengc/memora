package server

import (
	"github.com/ruifengc/memora/internal/store"
	"net/http"
	"strconv"
)

func (a API) registerDream(mux *http.ServeMux) {
	for _, route := range []string{"GET /v1/dream", "POST /v1/dream", "GET /v1/dream/{id}", "POST /v1/dream/{id}/publish", "POST /v1/dream/{id}/cancel", "GET /v1/archives", "POST /v1/restore"} {
		mux.HandleFunc(route, a.dream)
	}
}
func (a API) dream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	var result any
	var err error
	switch r.Pattern {
	case "POST /v1/dream":
		if a.organizer == nil {
			reply(w, 503, map[string]string{"error": "no model configured"})
			return
		}
		var q store.DreamRequest
		if !decode(w, r, 4096, &q) {
			return
		}
		result, err = a.store.StartDream(ctx, q)
	case "GET /v1/dream":
		result, err = a.store.Dreams(ctx)
	case "GET /v1/dream/{id}":
		result, err = a.store.Dream(ctx, id)
	case "POST /v1/dream/{id}/publish":
		var q struct {
			Approved []int `json:"approved"`
		}
		if !decode(w, r, 1<<20, &q) {
			return
		}
		result, err = a.store.PublishDream(ctx, id, q.Approved)
	case "POST /v1/dream/{id}/cancel":
		var q struct{}
		if !decode(w, r, 1024, &q) {
			return
		}
		err = a.store.StopDream(ctx, id, false)
		result = map[string]string{"state": "cancelled"}
	case "GET /v1/archives":
		offset := 0
		if s := r.URL.Query().Get("offset"); s != "" {
			offset, err = strconv.Atoi(s)
			if err != nil {
				a.fail(w, store.ErrInvalid)
				return
			}
		}
		result, err = a.store.Archives(ctx, offset)
	case "POST /v1/restore":
		var q struct {
			store.Ref
			Version string `json:"version"`
		}
		if !decode(w, r, 4096, &q) {
			return
		}
		err = a.store.Restore(ctx, q.Ref, q.Version)
		result = map[string]bool{"restored": true}
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	reply(w, 200, result)
}
