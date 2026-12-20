package summary

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ruifengc/aether-go/adapters"
	"github.com/ruifengc/memora/internal/store"
)

// Set MEMORA_LIVE_BASE_URL, MEMORA_LIVE_MODEL and MEMORA_LIVE_API_KEY to run
// this explicitly. The fixture contains no user data.
func TestLiveRememberCorrection(t *testing.T) {
	base, modelName, key := os.Getenv("MEMORA_LIVE_BASE_URL"), os.Getenv("MEMORA_LIVE_MODEL"), os.Getenv("MEMORA_LIVE_API_KEY")
	if base == "" || modelName == "" || key == "" {
		t.Skip("live model not configured")
	}
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ref := store.Ref{Project: "sample", Key: "display-timezone"}
	if _, err := db.PutMemory(ctx, ref, store.WriteMemory{Title: "Display timezone", Text: "The project displays timestamps in UTC."}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	model, err := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: base, Model: modelName, APIKey: key,
		Provider: os.Getenv("MEMORA_LIVE_PROVIDER"), DisableTools: true, MaxTokens: 2400})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := New(db, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	project := "sample"
	original := "synthetic raw source"
	input := store.RememberInput{ID: "live-correction", Project: &project, Agent: "live-test", Session: "1",
		Text:       "Correction: the user explicitly decided that displayed timestamps use Asia/Shanghai, replacing the earlier UTC choice.",
		Candidates: []store.Ref{ref}, Original: &original, Source: "synthetic-test"}
	result, err := worker.Remember(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "updated" || result.Memory == nil || result.Memory.Ref != ref || !strings.Contains(result.Memory.Text, "Asia/Shanghai") {
		t.Fatalf("correction was not integrated into the existing memory: %+v", result)
	}
	replayed, err := worker.Remember(ctx, input)
	if err != nil || replayed.Memory == nil || replayed.Memory.Version != result.Memory.Version {
		t.Fatalf("replay = %+v %v", replayed, err)
	}
	oldDetails, err := db.InspectMemory(ctx, ref, []string{"history"}, 0)
	old := oldDetails.History
	if err != nil || len(old.Items) != 1 {
		t.Fatalf("old version not retained: %+v %v", old, err)
	}
	t.Logf("model integrated a synthetic correction; action=%s, previous_versions=%d", result.Action, len(old.Items))
}

func TestLiveRememberFindsTopicWithoutKeywordMatch(t *testing.T) {
	base, modelName, key := os.Getenv("MEMORA_LIVE_BASE_URL"), os.Getenv("MEMORA_LIVE_MODEL"), os.Getenv("MEMORA_LIVE_API_KEY")
	if base == "" || modelName == "" || key == "" {
		t.Skip("live model not configured")
	}
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "live-navigation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ref := store.Ref{Project: "sample", Key: "format-choice"}
	if _, err := db.PutMemory(ctx, ref, store.WriteMemory{Title: "Historical selection", Text: "The audio codec uses AardvarkCodec."}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutTopic(ctx, store.Ref{Project: "sample", Key: "media-format"}, store.WriteTopic{
		Title: "音频编解码方案", Description: "音频格式选择及变更记录", Keys: []string{ref.Key},
	}, store.Condition{}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		if _, err := db.PutMemory(ctx, store.Ref{Project: "sample", Key: fmt.Sprintf("unrelated-%02d", i)},
			store.WriteMemory{Text: "Unrelated implementation detail."}, store.Condition{}); err != nil {
			t.Fatal(err)
		}
	}
	model, err := adapters.NewOpenAI(adapters.OpenAISettings{BaseURL: base, Model: modelName, APIKey: key,
		Provider: os.Getenv("MEMORA_LIVE_PROVIDER"), DisableTools: true, MaxTokens: 2400})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := New(db, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	project := "sample"
	input := store.RememberInput{ID: "live-navigation", Project: &project, Source: "synthetic-test",
		Text: "现在改为使用 ZebraMux 进行音频编解码，已明确替换此前的方案。"}
	hits, err := db.Search(ctx, nil, input.Text, 12)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range hits {
		if hit.Ref == ref {
			t.Fatal("fixture unexpectedly found the old memory using lexical memory search")
		}
	}
	result, err := worker.Remember(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "updated" || result.Memory == nil || result.Memory.Ref != ref || !strings.Contains(result.Memory.Text, "ZebraMux") {
		t.Fatalf("model did not navigate to the existing topic memory: %+v", result)
	}
	t.Logf("topic index surfaced the memory without a keyword hit; model action=%s", result.Action)
}
