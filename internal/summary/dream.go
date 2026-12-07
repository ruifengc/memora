package summary

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/ruifengc/memora/internal/store"
)

func (w *Worker) Dream(ctx context.Context, draft store.TopicDraft) (*store.WriteSynthesis, error) {
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	evidence := append([]store.TopicEvidence(nil), draft.Evidence...)
	for i := range evidence {
		evidence[i].Text = clip(evidence[i].Text, 1000)
	}
	input := struct {
		Task     string                `json:"task"`
		Topic    store.TopicLink       `json:"topic"`
		Current  *store.TopicSynthesis `json:"current,omitempty"`
		Evidence []store.TopicEvidence `json:"evidence"`
		MaxBytes int                   `json:"max_bytes"`
	}{"synthesize_topic", draft.Topic.TopicLink, draft.Topic.Synthesis, evidence, store.SynthesisBytes}
	output, err := w.runRequest(ctx, input)
	if err != nil {
		return nil, err
	}
	return parseSynthesis(output, draft.Evidence)
}

func parseSynthesis(output string, evidence []store.TopicEvidence) (*store.WriteSynthesis, error) {
	var result struct {
		Action string   `json:"action"`
		Text   string   `json:"text"`
		Keys   []string `json:"keys"`
	}
	invalid := errors.New("model returned an invalid topic synthesis")
	decoder := json.NewDecoder(strings.NewReader(output))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return nil, invalid
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, invalid
	}
	if result.Action == "keep" && result.Text == "" && len(result.Keys) == 0 {
		return nil, nil
	}
	if result.Action != "replace" || strings.TrimSpace(result.Text) == "" ||
		len(result.Text) > store.SynthesisBytes || len(result.Keys) == 0 || len(result.Keys) > len(evidence) {
		return nil, invalid
	}
	known := make(map[string]store.EvidenceRef, len(evidence))
	for _, note := range evidence {
		known[note.Key] = note.EvidenceRef
	}
	replacement := &store.WriteSynthesis{Text: strings.TrimSpace(result.Text)}
	for _, key := range result.Keys {
		ref, ok := known[key]
		if !ok {
			return nil, invalid
		}
		replacement.References = append(replacement.References, ref)
		delete(known, key)
	}
	return replacement, nil
}
