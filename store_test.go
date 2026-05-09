package main

import (
	"path/filepath"
	"testing"
)

type memorySecretStore struct {
	value string
}

func (m *memorySecretStore) Get() (string, error) {
	return m.value, nil
}

func (m *memorySecretStore) Set(value string) error {
	m.value = value
	return nil
}

func (m *memorySecretStore) Delete() error {
	m.value = ""
	return nil
}

func (m *memorySecretStore) Has() (bool, error) {
	return m.value != "", nil
}

func TestStoreChatLifecyclePersistsData(t *testing.T) {
	t.Parallel()

	secretStore := &memorySecretStore{}
	storePath := filepath.Join(t.TempDir(), "data.db")
	store, err := newStore(storePath, secretStore)
	if err != nil {
		t.Fatalf("newStore() error = %v", err)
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
		t.Fatalf("expected API key to come from secret store, got %q", settings.APIKey)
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
	if !view.Settings.HasAPIKey {
		t.Fatal("expected API key presence to be exposed in state view")
	}

	reloaded, err := newStore(storePath, secretStore)
	if err != nil {
		t.Fatalf("reloading store error = %v", err)
	}

	exported, err := reloaded.Export()
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	if got, want := exported.Settings.Model, model; got != want {
		t.Fatalf("expected model %q, got %q", want, got)
	}
	if exported.Settings.APIKey != "" {
		t.Fatalf("expected export to omit API key, got %q", exported.Settings.APIKey)
	}
	if got, want := len(exported.Conversations[0].Messages), 2; got != want {
		t.Fatalf("expected %d persisted messages, got %d", want, got)
	}
}

func TestReplaceStateNormalizesImportedData(t *testing.T) {
	t.Parallel()

	store, err := newStore(filepath.Join(t.TempDir(), "data.db"), &memorySecretStore{})
	if err != nil {
		t.Fatalf("newStore() error = %v", err)
	}

	view, err := store.ReplaceState(AppState{
		Settings: Settings{
			BaseURL: "",
			Model:   "",
			APIKey:  "should-not-import",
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
	if view.Settings.HasAPIKey {
		t.Fatal("expected imported API key to be ignored")
	}
}

func TestUpdateConversationSupportsPinArchiveAndRename(t *testing.T) {
	t.Parallel()

	store, err := newStore(filepath.Join(t.TempDir(), "data.db"), &memorySecretStore{})
	if err != nil {
		t.Fatalf("newStore() error = %v", err)
	}

	_, conversation, err := store.CreateConversation("Original")
	if err != nil {
		t.Fatalf("CreateConversation() error = %v", err)
	}

	title := "Renamed"
	pinned := true
	archived := true
	view, updated, err := store.UpdateConversation(ConversationUpdate{
		ID:       conversation.ID,
		Title:    &title,
		Pinned:   &pinned,
		Archived: &archived,
	})
	if err != nil {
		t.Fatalf("UpdateConversation() error = %v", err)
	}

	if updated.Title != title {
		t.Fatalf("expected title %q, got %q", title, updated.Title)
	}
	if !updated.Pinned {
		t.Fatal("expected conversation to be pinned")
	}
	if !updated.Archived {
		t.Fatal("expected conversation to be archived")
	}
	if got, want := view.Conversations[0].Title, title; got != want {
		t.Fatalf("expected persisted title %q, got %q", want, got)
	}
}
