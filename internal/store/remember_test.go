package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestRememberPreservesSourcesAndRejectsStaleCandidates(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "remember.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project := "memora"
	ref := Ref{Project: project, Key: "release"}
	other := Ref{Project: "another", Key: "explanation"}
	oldOriginal := "old private original"
	if _, err := s.PutMemory(ctx, ref, WriteMemory{Title: "Release", Text: "Use make publish.", Source: "codex:old", Original: &oldOriginal}, Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutMemory(ctx, other, WriteMemory{Text: "Related release evidence."}, Condition{}); err != nil {
		t.Fatal(err)
	}
	newOriginal := "new private original marker"
	input := RememberInput{ID: "update-1", Agent: "claude", Session: "session-1", Project: &project,
		Text: "Release now uses make ship.", Source: "claude:session-1", OccurredAt: "2026-12-10", Original: &newOriginal,
		Candidates: []Ref{ref, other}}
	draft, previous, err := s.PrepareRemember(ctx, input)
	if err != nil || previous != nil || draft.Input.Original != nil || len(draft.Candidates) < 2 {
		t.Fatalf("prepare = %+v %+v %v", draft, previous, err)
	}
	decision := RememberDecision{Action: "update", Target: &ref, Title: "Release", Text: "Use make ship; make publish is obsolete.",
		Relations: []Relation{{Type: "supports", Target: other}}}
	if _, err := s.PutMemory(ctx, Ref{Project: "elsewhere", Key: "concurrent"}, WriteMemory{Text: "Another agent saved this."}, Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitRemember(ctx, input, draft, decision); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted decision based on stale candidate set: %v", err)
	}
	if _, err := s.Observation(ctx, input.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale decision saved observation: %v", err)
	}
	draft, _, err = s.PrepareRemember(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	full, err := s.InspectRemember(ctx, draft, ref)
	if err != nil || full.Text != "Use make publish." {
		t.Fatalf("inspection = %+v %v", full, err)
	}
	result, err := s.CommitRemember(ctx, input, draft, decision)
	if err != nil || result.Action != "updated" || result.Memory == nil || !strings.Contains(result.Memory.Text, "make ship") || !result.Memory.HasOriginal {
		t.Fatalf("remember = %+v %v", result, err)
	}
	if got, err := s.GetOriginal(ctx, ref); err != nil || got != oldOriginal {
		t.Fatalf("old original lost: %q %v", got, err)
	}
	if got, err := s.ObservationOriginal(ctx, input.ID); err != nil || got != newOriginal {
		t.Fatalf("new original lost: %q %v", got, err)
	}
	historyDetails, err := s.InspectMemory(ctx, ref, []string{"history"}, 0)
	history := historyDetails.History
	if err != nil || len(history.Items) != 1 || history.Items[0].Version != full.Version {
		t.Fatalf("missing prior revision: %+v %v", history, err)
	}
	prior, err := s.Revision(ctx, ref, full.Version)
	if err != nil || prior.Text != full.Text || prior.Source != "codex:old" {
		t.Fatalf("prior revision = %+v %v", prior, err)
	}
	listDetails, err := s.InspectMemory(ctx, ref, []string{"sources"}, 0)
	list := listDetails.Sources
	if err != nil || len(list.Items) != 1 || list.Items[0].Source != input.Source || list.Items[0].OccurredAt != input.OccurredAt {
		t.Fatalf("source trace = %+v %v", list, err)
	}
	linksDetails, err := s.InspectMemory(ctx, other, []string{"related"}, 0)
	links := linksDetails.Related
	if err != nil || len(links.Items) != 1 || links.Items[0].Direction != "incoming" || links.Items[0].Memory.Ref != ref {
		t.Fatalf("cross-project relation = %+v %v", links, err)
	}
	found, err := s.Search(ctx, nil, "new private original marker", 10)
	if err != nil || len(found) != 0 {
		t.Fatalf("raw original indexed: %+v %v", found, err)
	}
	_, replay, err := s.PrepareRemember(ctx, input)
	if err != nil || replay == nil || replay.Action != "updated" || replay.Memory.Ref != ref {
		t.Fatalf("idempotent replay = %+v %v", replay, err)
	}
	input.Text = "different input"
	if _, _, err := s.PrepareRemember(ctx, input); !errors.Is(err, ErrConflict) {
		t.Fatalf("same id reused for different input: %v", err)
	}
	input.ID = "new-event"
	draft, _, err = s.PrepareRemember(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutContext(ctx, project, WriteContext{Text: "A new project summary."}, Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitRemember(ctx, input, draft, RememberDecision{Action: "skip"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted decision based on a changed project index: %v", err)
	}
	draft, _, err = s.PrepareRemember(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRelations(ctx, ref, nil, Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitRemember(ctx, input, draft, RememberDecision{Action: "skip"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted decision based on changed relations: %v", err)
	}
}

func TestRelationsAreBoundedCrossProjectAndVersioned(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "relations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := Ref{Project: "a", Key: "root"}
	if _, err := s.PutMemory(ctx, root, WriteMemory{Text: "Root"}, Condition{}); err != nil {
		t.Fatal(err)
	}
	items := make([]Relation, 23)
	for i := range items {
		ref := Ref{Project: "b", Key: fmt.Sprintf("note-%02d", i)}
		if _, err := s.PutMemory(ctx, ref, WriteMemory{Text: "Related evidence"}, Condition{}); err != nil {
			t.Fatal(err)
		}
		items[i] = Relation{Type: "supports", Target: ref}
	}
	empty, err := s.Relations(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.PutRelations(ctx, root, items, Condition{Match: empty.Version})
	if err != nil || len(saved.Items) != 23 || saved.Version == empty.Version {
		t.Fatalf("save relation set = %+v %v", saved, err)
	}
	if _, err := s.PutRelations(ctx, root, nil, Condition{Match: empty.Version}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale relation edit = %v", err)
	}
	bad := append([]Relation{}, items...)
	bad = append(bad, Relation{Type: "supports", Target: Ref{Project: "b", Key: "missing"}})
	if _, err := s.PutRelations(ctx, root, bad, Condition{Match: saved.Version}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dangling target = %v", err)
	}
	current, _ := s.Relations(ctx, root)
	if current.Version != saved.Version || len(current.Items) != 23 {
		t.Fatal("invalid edit partially changed relation set")
	}
	firstDetails, err := s.InspectMemory(ctx, root, []string{"related"}, 0)
	first := firstDetails.Related
	if err != nil || len(first.Items) != 20 || first.Next == 0 {
		t.Fatalf("first page = %+v %v", first, err)
	}
	lastDetails, err := s.InspectMemory(ctx, root, []string{"related"}, first.Next)
	last := lastDetails.Related
	if err != nil || len(last.Items) != 3 || last.Next != 0 {
		t.Fatalf("last page = %+v %v", last, err)
	}
	if err := s.DeleteMemory(ctx, items[0].Target, Condition{}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Relations(ctx, root)
	if err != nil || len(after.Items) != 22 || after.Version == saved.Version {
		t.Fatalf("delete did not invalidate relation set: %+v %v", after, err)
	}
}

func TestRememberUsesTopicIndexWhenMemoryWordingDiffers(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ref := Ref{Project: "sample", Key: "old-choice"}
	if _, err := s.PutMemory(ctx, ref, WriteMemory{Text: "The audio codec uses AardvarkCodec."}, Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutTopic(ctx, Ref{Project: "sample", Key: "audio"}, WriteTopic{
		Title: "音频编解码方案", Description: "音频格式选择及变更记录", Keys: []string{ref.Key},
	}, Condition{}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if _, err := s.PutMemory(ctx, Ref{Project: "sample", Key: fmt.Sprintf("other-%02d", i)}, WriteMemory{Text: "Unrelated implementation detail."}, Condition{}); err != nil {
			t.Fatal(err)
		}
	}
	project := "sample"
	input := RememberInput{ID: "new-observation", Project: &project, Text: "现在使用 ZebraMux 进行音频编解码，替换此前的方案。"}
	hits, err := s.Search(ctx, nil, input.Text, 12)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range hits {
		if hit.Ref == ref {
			t.Fatal("test fixture unexpectedly matched the memory text")
		}
	}
	draft, _, err := s.PrepareRemember(ctx, input)
	if err != nil || !candidateInDraft(draft, ref) {
		t.Fatalf("topic did not surface its memory: %+v %v", draft.Candidates, err)
	}
}

func TestRememberCreateKeepSkipAndSourceDeletion(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project := "sample"
	original := "unindexed-source-unique"
	first := RememberInput{ID: "event-1", Project: &project, Agent: "codex", Session: "s1",
		Text: "The user prefers concise responses.", Source: "codex:s1", Original: &original}
	draft, _, err := s.PrepareRemember(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	created, err := s.CommitRemember(ctx, first, draft, RememberDecision{Action: "create", Project: project,
		Title: "Communication style", Text: "The user prefers concise responses."})
	if err != nil || created.Action != "created" || created.Memory == nil || !created.Memory.HasOriginal {
		t.Fatalf("create = %+v %v", created, err)
	}
	ref := created.Memory.Ref
	if got, err := s.GetOriginal(ctx, ref); err != nil || got != original {
		t.Fatalf("observation-backed original = %q %v", got, err)
	}
	second := RememberInput{ID: "event-2", Project: &project, Agent: "codex", Session: "s1", Text: "请简洁。", Source: "codex:s1"}
	draft, _, err = s.PrepareRemember(ctx, second)
	if err != nil || !candidateInDraft(draft, ref) {
		t.Fatalf("same-session source did not identify the memory: %+v %v", draft.Candidates, err)
	}
	kept, err := s.CommitRemember(ctx, second, draft, RememberDecision{Action: "keep", Target: &ref})
	if err != nil || kept.Action != "kept" || kept.Memory == nil || kept.Memory.Version != created.Memory.Version {
		t.Fatalf("keep = %+v %v", kept, err)
	}
	sourcesDetails, err := s.InspectMemory(ctx, ref, []string{"sources"}, 0)
	sources := sourcesDetails.Sources
	if err != nil || len(sources.Items) != 2 {
		t.Fatalf("sources = %+v %v", sources, err)
	}
	skipRaw := "ephemeral-source-only"
	third := RememberInput{ID: "event-3", Text: "A temporary detail.", Original: &skipRaw}
	draft, _, err = s.PrepareRemember(ctx, third)
	if err != nil {
		t.Fatal(err)
	}
	skipped, err := s.CommitRemember(ctx, third, draft, RememberDecision{Action: "skip"})
	if err != nil || skipped.Action != "skipped" || skipped.Memory != nil {
		t.Fatalf("skip = %+v %v", skipped, err)
	}
	if got, err := s.ObservationOriginal(ctx, third.ID); err != nil || got != skipRaw {
		t.Fatalf("skipped observation source = %q %v", got, err)
	}
	if skippedSource, err := s.Observation(ctx, third.ID); err != nil || skippedSource.Text != "" {
		t.Fatalf("discarded input was retained as text: %+v %v", skippedSource, err)
	}
	if err := s.DeleteObservation(ctx, third.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Observation(ctx, third.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("source deletion = %v", err)
	}
	if err := s.DeleteObservation(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetMemory(ctx, ref)
	if err != nil || current.HasOriginal || current.Version == created.Memory.Version {
		t.Fatalf("original metadata after deletion = %+v %v", current, err)
	}
	if _, err := s.GetOriginal(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted original still returned: %v", err)
	}
}

func TestRememberScopeAndReleasedReceipt(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project := "a"
	input := RememberInput{ID: "event1", Project: &project, Text: "Zebramux audio"}
	create := func() Ref {
		draft, prev, err := s.PrepareRemember(ctx, input)
		if err != nil || prev != nil {
			t.Fatalf("prepare: %v %v", prev, err)
		}
		result, err := s.CommitRemember(ctx, input, draft, RememberDecision{Action: "create", Project: project, Text: input.Text})
		if err != nil {
			t.Fatal(err)
		}
		return result.Memory.Ref
	}
	first := create()
	if err = s.DeleteObservation(ctx, input.ID); err != nil {
		t.Fatal(err)
	}
	if create() == first {
		t.Fatal("reused existing memory")
	}
	for _, scope := range []string{"b", ""} {
		input := RememberInput{ID: "event2", Project: &scope, Text: "new", Candidates: []Ref{first}}
		draft, _, err := s.PrepareRemember(ctx, input)
		if err != nil || !candidateInDraft(draft, first) {
			t.Fatalf("candidate: %v", err)
		}
		for _, action := range []string{"keep", "update"} {
			_, err = s.CommitRemember(ctx, input, draft, RememberDecision{Action: action, Target: &first, Text: "changed"})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("scope %q accepted %s: %v", scope, action, err)
			}
		}
	}
}
