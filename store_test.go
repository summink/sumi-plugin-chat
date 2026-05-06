package main

import (
	"path/filepath"
	"testing"
)

func TestStoreChatLifecyclePersistsData(t *testing.T) {
	t.Parallel()

	storePath := filepath.Join(t.TempDir(), "data.json")
	store, err := NewStore(storePath)
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	apiKey := "secret-key"
	baseURL := "https://example.com/v1"
	model := "demo-model"
	systemPrompt := "Be brief."

	if _, err := store.UpdateSettings(SettingsUpdate{
		APIKey:       &apiKey,
		BaseURL:      &baseURL,
		Model:        &model,
		SystemPrompt: &systemPrompt,
	}); err != nil {
		t.Fatalf("UpdateSettings() error = %v", err)
	}

	conversation, settings, err := store.BeginChatTurn("", "hello local server")
	if err != nil {
		t.Fatalf("BeginChatTurn() error = %v", err)
	}

	if conversation.ID == "" {
		t.Fatal("expected conversation ID to be created")
	}
	if settings.APIKey != apiKey {
		t.Fatalf("expected API key to be persisted, got %q", settings.APIKey)
	}
	if got, want := len(conversation.Messages), 1; got != want {
		t.Fatalf("expected %d message, got %d", want, got)
	}

	view, err := store.CompleteChatTurn(conversation.ID, "hi there")
	if err != nil {
		t.Fatalf("CompleteChatTurn() error = %v", err)
	}

	if got, want := len(view.Conversations), 1; got != want {
		t.Fatalf("expected %d conversation, got %d", want, got)
	}
	if got, want := len(view.Conversations[0].Messages), 2; got != want {
		t.Fatalf("expected %d messages, got %d", want, got)
	}

	reloaded, err := NewStore(storePath)
	if err != nil {
		t.Fatalf("reloading store error = %v", err)
	}

	exported := reloaded.Export()
	if got, want := exported.Settings.Model, model; got != want {
		t.Fatalf("expected model %q, got %q", want, got)
	}
	if got, want := len(exported.Conversations[0].Messages), 2; got != want {
		t.Fatalf("expected %d persisted messages, got %d", want, got)
	}
}

func TestReplaceStateNormalizesImportedData(t *testing.T) {
	t.Parallel()

	store, err := NewStore(filepath.Join(t.TempDir(), "data.json"))
	if err != nil {
		t.Fatalf("NewStore() error = %v", err)
	}

	view, err := store.ReplaceState(AppState{
		Settings: Settings{
			BaseURL: "",
			Model:   "",
		},
		Conversations: []Conversation{
			{
				Messages: []Message{
					{Role: "user", Content: "  first imported message  "},
					{Role: "assistant", Content: " imported answer "},
					{Role: "invalid", Content: "skip me"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("ReplaceState() error = %v", err)
	}

	if got, want := view.Settings.BaseURL, defaultBaseURL; got != want {
		t.Fatalf("expected default base URL %q, got %q", want, got)
	}
	if got, want := view.Settings.Model, defaultModel; got != want {
		t.Fatalf("expected default model %q, got %q", want, got)
	}
	if got, want := len(view.Conversations), 1; got != want {
		t.Fatalf("expected %d conversation, got %d", want, got)
	}
	if got, want := view.Conversations[0].Title, "first imported message"; got != want {
		t.Fatalf("expected title %q, got %q", want, got)
	}
	if got, want := len(view.Conversations[0].Messages), 2; got != want {
		t.Fatalf("expected %d normalized messages, got %d", want, got)
	}
}
