package summary

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ruifengc/memora/internal/store"
)

func parseRememberDecision(output string) (store.RememberDecision, error) {
	var result store.RememberDecision
	d := json.NewDecoder(strings.NewReader(output))
	d.DisallowUnknownFields()
	if err := d.Decode(&result); err != nil {
		return store.RememberDecision{}, errors.New("invalid memory decision")
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return store.RememberDecision{}, errors.New("invalid memory decision")
	}
	return result, nil
}

// Remember asks the model to select a route, then reads a complete candidate
// before it can rewrite it. Each attempt publishes against its read snapshot.
func (w *Worker) Remember(ctx context.Context, input store.RememberInput) (store.RememberResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 27*time.Second)
	defer cancel()
	if input.ID == "" {
		id, err := store.NewRememberID()
		if err != nil {
			return store.RememberResult{}, err
		}
		input.ID = id
	}
	for attempt := 0; attempt < 2; attempt++ {
		result, err := w.rememberOnce(ctx, input)
		if !errors.Is(err, store.ErrConflict) || ctx.Err() != nil {
			return result, err
		}
	}
	return store.RememberResult{}, store.ErrConflict
}

func (w *Worker) rememberOnce(ctx context.Context, input store.RememberInput) (store.RememberResult, error) {
	draft, previous, err := w.store.PrepareRemember(ctx, input)
	if err != nil {
		return store.RememberResult{}, err
	}
	if previous != nil {
		return *previous, nil
	}
	var output string
	var decision store.RememberDecision
	visited := make(map[string]bool)
	for browses := 0; ; browses++ {
		selection := struct {
			Task  string              `json:"task"`
			Draft store.RememberDraft `json:"draft"`
		}{Task: "remember_select", Draft: draft}
		output, err = w.runRequest(ctx, selection)
		if err != nil {
			return store.RememberResult{}, err
		}
		decision, err = parseRememberDecision(output)
		if err != nil {
			return store.RememberResult{}, err
		}
		if decision.Action != "browse" {
			break
		}
		route := decision.Project + "\x00" + decision.Topic + "\x00" + decision.After
		if browses >= 3 || visited[route] || decision.Target != nil || len(decision.Relations) != 0 || decision.Text != "" || decision.Title != "" {
			return store.RememberResult{}, errors.New("invalid or repeated memory navigation")
		}
		visited[route] = true
		if err := w.store.BrowseRemember(ctx, &draft, decision.Project, decision.Topic, decision.After); err != nil {
			if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
				return store.RememberResult{}, errors.New("model selected an unknown memory route")
			}
			return store.RememberResult{}, err
		}
	}
	switch decision.Action {
	case "skip", "create":
		// A creation cannot refer to or overwrite a candidate.
		if decision.Target != nil || decision.Topic != "" || decision.After != "" {
			return store.RememberResult{}, errors.New("invalid memory selection")
		}
	case "inspect":
		if decision.Target == nil || len(decision.Relations) != 0 || decision.Text != "" || decision.Title != "" || decision.Project != "" || decision.Topic != "" || decision.After != "" {
			return store.RememberResult{}, errors.New("invalid memory selection")
		}
		memory, err := w.store.InspectRemember(ctx, draft, *decision.Target)
		if err != nil {
			if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
				return store.RememberResult{}, errors.New("model selected an unknown candidate")
			}
			return store.RememberResult{}, err
		}
		inspection := struct {
			Task       string                    `json:"task"`
			Input      store.RememberInput       `json:"input"`
			Memory     store.Memory              `json:"memory"`
			Projects   []store.ProjectLink       `json:"projects,omitempty"`
			Candidates []store.RememberCandidate `json:"candidates"`
		}{"remember_inspect", draft.Input, memory, draft.Projects, draft.Candidates}
		output, err = w.runRequest(ctx, inspection)
		if err != nil {
			return store.RememberResult{}, err
		}
		inspected, err := parseRememberDecision(output)
		if err != nil {
			return store.RememberResult{}, err
		}
		if inspected.Target != nil {
			return store.RememberResult{}, errors.New("unexpected target in memory revision")
		}
		switch inspected.Action {
		case "keep", "update":
			inspected.Target = &memory.Ref
			if inspected.Action == "update" && inspected.Title == "" {
				inspected.Title = memory.Title
			}
		case "create":
		default:
			return store.RememberResult{}, errors.New("invalid memory revision")
		}
		decision = inspected
	default:
		return store.RememberResult{}, errors.New("invalid memory selection")
	}
	result, err := w.store.CommitRemember(ctx, input, draft, decision)
	if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
		return store.RememberResult{}, fmt.Errorf("model produced an invalid memory revision: %w", errors.New("invalid response"))
	}
	return result, err
}
