package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultBaseURL      = "https://api.openai.com/v1"
	defaultModel        = "gpt-4.1-mini"
	defaultSystemPrompt = "You are a concise and helpful AI assistant."
)

type Settings struct {
	APIKey       string `json:"apiKey,omitempty"`
	BaseURL      string `json:"baseUrl"`
	Model        string `json:"model"`
	SystemPrompt string `json:"systemPrompt"`
}

type SettingsView struct {
	HasAPIKey    bool   `json:"hasApiKey"`
	BaseURL      string `json:"baseUrl"`
	Model        string `json:"model"`
	SystemPrompt string `json:"systemPrompt"`
}

type Message struct {
	ID        string    `json:"id"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
}

type Conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Messages  []Message `json:"messages"`
}

type AppState struct {
	Settings      Settings       `json:"settings"`
	Conversations []Conversation `json:"conversations"`
}

type StateView struct {
	Settings      SettingsView   `json:"settings"`
	Conversations []Conversation `json:"conversations"`
}

type SettingsUpdate struct {
	APIKey       *string
	ClearAPIKey  bool
	BaseURL      *string
	Model        *string
	SystemPrompt *string
}

type Store struct {
	mu    sync.RWMutex
	path  string
	state AppState
}

func NewStore(path string) (*Store, error) {
	store := &Store{path: path}

	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}

		store.state = defaultState()
		if err := store.saveLocked(); err != nil {
			return nil, err
		}
		return store, nil
	}

	if len(strings.TrimSpace(string(data))) == 0 {
		store.state = defaultState()
		if err := store.saveLocked(); err != nil {
			return nil, err
		}
		return store, nil
	}

	if err := json.Unmarshal(data, &store.state); err != nil {
		return nil, err
	}

	store.state = normalizeState(store.state)
	if err := store.saveLocked(); err != nil {
		return nil, err
	}

	return store, nil
}

func (s *Store) StateView() StateView {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return buildStateView(s.state)
}

func (s *Store) Export() AppState {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return cloneState(s.state)
}

func (s *Store) UpdateSettings(update SettingsUpdate) (StateView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if update.ClearAPIKey {
		s.state.Settings.APIKey = ""
	}
	if update.APIKey != nil {
		trimmed := strings.TrimSpace(*update.APIKey)
		if trimmed != "" {
			s.state.Settings.APIKey = trimmed
		}
	}
	if update.BaseURL != nil {
		s.state.Settings.BaseURL = strings.TrimSpace(*update.BaseURL)
	}
	if update.Model != nil {
		s.state.Settings.Model = strings.TrimSpace(*update.Model)
	}
	if update.SystemPrompt != nil {
		s.state.Settings.SystemPrompt = strings.TrimSpace(*update.SystemPrompt)
	}

	s.state.Settings = normalizeSettings(s.state.Settings)
	if err := s.saveLocked(); err != nil {
		return StateView{}, err
	}

	return buildStateView(s.state), nil
}

func (s *Store) CreateConversation(title string) (StateView, Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	conversation := Conversation{
		ID:        newID("conv"),
		Title:     chooseTitle(title, "New chat"),
		CreatedAt: now,
		UpdatedAt: now,
		Messages:  []Message{},
	}

	s.state.Conversations = append(s.state.Conversations, conversation)
	if err := s.saveLocked(); err != nil {
		return StateView{}, Conversation{}, err
	}

	return buildStateView(s.state), cloneConversation(conversation), nil
}

func (s *Store) DeleteConversation(id string) (StateView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	target := strings.TrimSpace(id)
	if target == "" {
		return StateView{}, fmt.Errorf("conversation id is required")
	}

	filtered := s.state.Conversations[:0]
	found := false
	for _, conversation := range s.state.Conversations {
		if conversation.ID == target {
			found = true
			continue
		}
		filtered = append(filtered, conversation)
	}

	if !found {
		return StateView{}, fmt.Errorf("conversation not found")
	}

	s.state.Conversations = filtered
	if err := s.saveLocked(); err != nil {
		return StateView{}, err
	}

	return buildStateView(s.state), nil
}

func (s *Store) BeginChatTurn(conversationID, userMessage string) (Conversation, Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	content := strings.TrimSpace(userMessage)
	if content == "" {
		return Conversation{}, Settings{}, fmt.Errorf("message is required")
	}

	now := time.Now().UTC()
	conversation := s.findConversationLocked(strings.TrimSpace(conversationID))
	if conversation == nil {
		newConversation := Conversation{
			ID:        newID("conv"),
			Title:     generateTitle(content),
			CreatedAt: now,
			UpdatedAt: now,
			Messages:  []Message{},
		}
		s.state.Conversations = append(s.state.Conversations, newConversation)
		conversation = &s.state.Conversations[len(s.state.Conversations)-1]
	}

	if len(conversation.Messages) == 0 || strings.TrimSpace(conversation.Title) == "" || conversation.Title == "New chat" {
		conversation.Title = generateTitle(content)
	}

	conversation.Messages = append(conversation.Messages, Message{
		ID:        newID("msg"),
		Role:      "user",
		Content:   content,
		CreatedAt: now,
	})
	conversation.UpdatedAt = now

	if err := s.saveLocked(); err != nil {
		return Conversation{}, Settings{}, err
	}

	return cloneConversation(*conversation), cloneSettings(s.state.Settings), nil
}

func (s *Store) CompleteChatTurn(conversationID, assistantMessage string) (StateView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	content := strings.TrimSpace(assistantMessage)
	if content == "" {
		return StateView{}, fmt.Errorf("assistant message is required")
	}

	conversation := s.findConversationLocked(strings.TrimSpace(conversationID))
	if conversation == nil {
		return StateView{}, fmt.Errorf("conversation not found")
	}

	now := time.Now().UTC()
	conversation.Messages = append(conversation.Messages, Message{
		ID:        newID("msg"),
		Role:      "assistant",
		Content:   content,
		CreatedAt: now,
	})
	conversation.UpdatedAt = now

	if err := s.saveLocked(); err != nil {
		return StateView{}, err
	}

	return buildStateView(s.state), nil
}

func (s *Store) ReplaceState(imported AppState) (StateView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state = normalizeState(imported)
	if err := s.saveLocked(); err != nil {
		return StateView{}, err
	}

	return buildStateView(s.state), nil
}

func (s *Store) findConversationLocked(id string) *Conversation {
	if id == "" {
		return nil
	}

	for index := range s.state.Conversations {
		if s.state.Conversations[index].ID == id {
			return &s.state.Conversations[index]
		}
	}

	return nil
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}

	payload, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}

	tempFile := s.path + ".tmp"
	if err := os.WriteFile(tempFile, payload, 0o644); err != nil {
		return err
	}

	return os.Rename(tempFile, s.path)
}

func defaultState() AppState {
	return normalizeState(AppState{})
}

func normalizeState(state AppState) AppState {
	normalized := AppState{
		Settings:      normalizeSettings(state.Settings),
		Conversations: make([]Conversation, 0, len(state.Conversations)),
	}

	now := time.Now().UTC()
	for index, conversation := range state.Conversations {
		if trimmed := normalizeConversation(conversation, index, now); trimmed != nil {
			normalized.Conversations = append(normalized.Conversations, *trimmed)
		}
	}

	return normalized
}

func normalizeConversation(conversation Conversation, index int, now time.Time) *Conversation {
	if conversation.ID == "" {
		conversation.ID = newID("conv")
	}

	if conversation.CreatedAt.IsZero() {
		conversation.CreatedAt = now
	}
	if conversation.UpdatedAt.IsZero() {
		conversation.UpdatedAt = conversation.CreatedAt
	}

	normalizedMessages := make([]Message, 0, len(conversation.Messages))
	for _, message := range conversation.Messages {
		message.Role = normalizeRole(message.Role)
		message.Content = strings.TrimSpace(message.Content)
		if message.Role == "" || message.Content == "" {
			continue
		}
		if message.ID == "" {
			message.ID = newID("msg")
		}
		if message.CreatedAt.IsZero() {
			message.CreatedAt = conversation.CreatedAt
		}
		normalizedMessages = append(normalizedMessages, message)
		if message.CreatedAt.After(conversation.UpdatedAt) {
			conversation.UpdatedAt = message.CreatedAt
		}
	}

	conversation.Messages = normalizedMessages
	conversation.Title = strings.TrimSpace(conversation.Title)
	if conversation.Title == "" {
		if len(conversation.Messages) > 0 {
			conversation.Title = generateTitle(conversation.Messages[0].Content)
		} else {
			conversation.Title = fmt.Sprintf("Chat %d", index+1)
		}
	}

	return &conversation
}

func normalizeSettings(settings Settings) Settings {
	settings.APIKey = strings.TrimSpace(settings.APIKey)
	settings.BaseURL = strings.TrimSpace(settings.BaseURL)
	settings.Model = strings.TrimSpace(settings.Model)
	settings.SystemPrompt = strings.TrimSpace(settings.SystemPrompt)

	if settings.BaseURL == "" {
		settings.BaseURL = defaultBaseURL
	}
	if settings.Model == "" {
		settings.Model = defaultModel
	}
	if settings.SystemPrompt == "" {
		settings.SystemPrompt = defaultSystemPrompt
	}

	return settings
}

func normalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "system", "user", "assistant":
		return strings.ToLower(strings.TrimSpace(role))
	default:
		return ""
	}
}

func buildStateView(state AppState) StateView {
	return StateView{
		Settings: SettingsView{
			HasAPIKey:    strings.TrimSpace(state.Settings.APIKey) != "",
			BaseURL:      state.Settings.BaseURL,
			Model:        state.Settings.Model,
			SystemPrompt: state.Settings.SystemPrompt,
		},
		Conversations: cloneConversations(state.Conversations),
	}
}

func cloneState(state AppState) AppState {
	return AppState{
		Settings:      cloneSettings(state.Settings),
		Conversations: cloneConversations(state.Conversations),
	}
}

func cloneSettings(settings Settings) Settings {
	return Settings{
		APIKey:       settings.APIKey,
		BaseURL:      settings.BaseURL,
		Model:        settings.Model,
		SystemPrompt: settings.SystemPrompt,
	}
}

func cloneConversations(conversations []Conversation) []Conversation {
	cloned := make([]Conversation, 0, len(conversations))
	for _, conversation := range conversations {
		cloned = append(cloned, cloneConversation(conversation))
	}
	return cloned
}

func cloneConversation(conversation Conversation) Conversation {
	cloned := Conversation{
		ID:        conversation.ID,
		Title:     conversation.Title,
		CreatedAt: conversation.CreatedAt,
		UpdatedAt: conversation.UpdatedAt,
		Messages:  make([]Message, len(conversation.Messages)),
	}

	copy(cloned.Messages, conversation.Messages)
	return cloned
}

func chooseTitle(value, fallback string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}

func generateTitle(message string) string {
	collapsed := strings.Join(strings.Fields(strings.TrimSpace(message)), " ")
	if collapsed == "" {
		return "New chat"
	}

	runes := []rune(collapsed)
	if len(runes) <= 32 {
		return collapsed
	}

	return string(runes[:32]) + "..."
}

func newID(prefix string) string {
	buffer := make([]byte, 8)
	if _, err := rand.Read(buffer); err == nil {
		return prefix + "_" + hex.EncodeToString(buffer)
	}

	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}
