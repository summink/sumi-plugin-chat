package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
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
	Pinned    bool      `json:"pinned"`
	Archived  bool      `json:"archived"`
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

type ConversationUpdate struct {
	ID       string
	Title    *string
	Pinned   *bool
	Archived *bool
}

type Store struct {
	db          *sql.DB
	path        string
	secretStore SecretStore
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}

	return s.db.Close()
}

func NewStore(path string) (*Store, error) {
	secretStore, err := newSystemSecretStore()
	if err != nil {
		return nil, err
	}

	return newStore(path, secretStore)
}

func newStore(path string, secretStore SecretStore) (*Store, error) {
	if secretStore == nil {
		return nil, fmt.Errorf("secret store is required")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}

	_, statErr := os.Stat(path)
	isNewDatabase := os.IsNotExist(statErr)
	if statErr != nil && !os.IsNotExist(statErr) {
		return nil, statErr
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	store := &Store{
		db:          db,
		path:        path,
		secretStore: secretStore,
	}

	if err := store.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err := store.ensureDefaultSettings(); err != nil {
		_ = db.Close()
		return nil, err
	}

	if err := store.migrateLegacyJSON(isNewDatabase); err != nil {
		_ = db.Close()
		return nil, err
	}

	return store, nil
}

func (s *Store) StateView() (StateView, error) {
	settings, err := s.loadSettings()
	if err != nil {
		return StateView{}, err
	}

	hasAPIKey, err := s.secretStore.Has()
	if err != nil {
		return StateView{}, err
	}

	conversations, err := s.loadConversations()
	if err != nil {
		return StateView{}, err
	}

	return StateView{
		Settings: SettingsView{
			HasAPIKey:    hasAPIKey,
			BaseURL:      settings.BaseURL,
			Model:        settings.Model,
			SystemPrompt: settings.SystemPrompt,
		},
		Conversations: conversations,
	}, nil
}

func (s *Store) Export() (AppState, error) {
	settings, err := s.loadSettings()
	if err != nil {
		return AppState{}, err
	}

	conversations, err := s.loadConversations()
	if err != nil {
		return AppState{}, err
	}

	settings.APIKey = ""

	return AppState{
		Settings:      settings,
		Conversations: conversations,
	}, nil
}

func (s *Store) UpdateSettings(update SettingsUpdate) (StateView, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return StateView{}, err
	}
	defer tx.Rollback()

	settings, err := loadSettingsTx(tx)
	if err != nil {
		return StateView{}, err
	}

	if update.BaseURL != nil {
		settings.BaseURL = strings.TrimSpace(*update.BaseURL)
	}
	if update.Model != nil {
		settings.Model = strings.TrimSpace(*update.Model)
	}
	if update.SystemPrompt != nil {
		settings.SystemPrompt = strings.TrimSpace(*update.SystemPrompt)
	}

	settings = normalizeSettings(settings)
	if err := saveSettingsTx(tx, settings); err != nil {
		return StateView{}, err
	}

	if err := tx.Commit(); err != nil {
		return StateView{}, err
	}

	if update.ClearAPIKey {
		if err := s.secretStore.Delete(); err != nil {
			return StateView{}, err
		}
	}

	if update.APIKey != nil {
		trimmed := strings.TrimSpace(*update.APIKey)
		if trimmed != "" {
			if err := s.secretStore.Set(trimmed); err != nil {
				return StateView{}, err
			}
		}
	}

	return s.StateView()
}

func (s *Store) CreateConversation(title string) (StateView, Conversation, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return StateView{}, Conversation{}, err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	conversation := Conversation{
		ID:        newID("conv"),
		Title:     chooseTitle(title, "New chat"),
		Pinned:    false,
		Archived:  false,
		CreatedAt: now,
		UpdatedAt: now,
		Messages:  []Message{},
	}

	if err := insertConversationTx(tx, conversation); err != nil {
		return StateView{}, Conversation{}, err
	}

	if err := tx.Commit(); err != nil {
		return StateView{}, Conversation{}, err
	}

	state, err := s.StateView()
	if err != nil {
		return StateView{}, Conversation{}, err
	}

	return state, conversation, nil
}

func (s *Store) UpdateConversation(update ConversationUpdate) (StateView, Conversation, error) {
	targetID := strings.TrimSpace(update.ID)
	if targetID == "" {
		return StateView{}, Conversation{}, fmt.Errorf("conversation id is required")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return StateView{}, Conversation{}, err
	}
	defer tx.Rollback()

	conversation, err := loadConversationTx(tx, targetID)
	if err != nil {
		return StateView{}, Conversation{}, err
	}

	changed := false
	if update.Title != nil {
		conversation.Title = chooseTitle(*update.Title, conversation.Title)
		changed = true
	}
	if update.Pinned != nil {
		conversation.Pinned = *update.Pinned
		changed = true
	}
	if update.Archived != nil {
		conversation.Archived = *update.Archived
		changed = true
	}

	if !changed {
		return StateView{}, Conversation{}, fmt.Errorf("no conversation changes provided")
	}

	conversation.UpdatedAt = time.Now().UTC()
	if err := updateConversationTx(tx, conversation); err != nil {
		return StateView{}, Conversation{}, err
	}

	if err := tx.Commit(); err != nil {
		return StateView{}, Conversation{}, err
	}

	state, err := s.StateView()
	if err != nil {
		return StateView{}, Conversation{}, err
	}

	return state, conversation, nil
}

func (s *Store) DeleteConversation(id string) (StateView, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return StateView{}, fmt.Errorf("conversation id is required")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return StateView{}, err
	}
	defer tx.Rollback()

	result, err := tx.Exec(`DELETE FROM conversations WHERE id = ?`, targetID)
	if err != nil {
		return StateView{}, err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return StateView{}, err
	}
	if affected == 0 {
		return StateView{}, fmt.Errorf("conversation not found")
	}

	if err := tx.Commit(); err != nil {
		return StateView{}, err
	}

	return s.StateView()
}

func (s *Store) BeginChatTurn(conversationID, userMessage string) (Conversation, Settings, error) {
	content := strings.TrimSpace(userMessage)
	if content == "" {
		return Conversation{}, Settings{}, fmt.Errorf("message is required")
	}

	settings, err := s.loadSettings()
	if err != nil {
		return Conversation{}, Settings{}, err
	}

	apiKey, err := s.secretStore.Get()
	if err != nil {
		return Conversation{}, Settings{}, err
	}
	settings.APIKey = apiKey

	tx, err := s.db.Begin()
	if err != nil {
		return Conversation{}, Settings{}, err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	targetID := strings.TrimSpace(conversationID)

	var conversation Conversation
	if targetID == "" {
		conversation = Conversation{
			ID:        newID("conv"),
			Title:     generateTitle(content),
			Pinned:    false,
			Archived:  false,
			CreatedAt: now,
			UpdatedAt: now,
			Messages:  []Message{},
		}
		if err := insertConversationTx(tx, conversation); err != nil {
			return Conversation{}, Settings{}, err
		}
	} else {
		conversation, err = loadConversationTx(tx, targetID)
		if err != nil {
			return Conversation{}, Settings{}, err
		}
		if len(conversation.Messages) == 0 || strings.TrimSpace(conversation.Title) == "" || conversation.Title == "New chat" {
			conversation.Title = generateTitle(content)
		}
		if conversation.Archived {
			conversation.Archived = false
		}
		conversation.UpdatedAt = now
		if err := updateConversationTx(tx, conversation); err != nil {
			return Conversation{}, Settings{}, err
		}
	}

	message := Message{
		ID:        newID("msg"),
		Role:      "user",
		Content:   content,
		CreatedAt: now,
	}
	if err := insertMessageTx(tx, conversation.ID, message); err != nil {
		return Conversation{}, Settings{}, err
	}

	conversation.Messages = append(conversation.Messages, message)
	conversation.UpdatedAt = now
	if err := updateConversationTx(tx, conversation); err != nil {
		return Conversation{}, Settings{}, err
	}

	if err := tx.Commit(); err != nil {
		return Conversation{}, Settings{}, err
	}

	return conversation, settings, nil
}

func (s *Store) CompleteChatTurn(conversationID, assistantMessage string) (StateView, error) {
	targetID := strings.TrimSpace(conversationID)
	if targetID == "" {
		return StateView{}, fmt.Errorf("conversation id is required")
	}

	content := strings.TrimSpace(assistantMessage)
	if content == "" {
		return StateView{}, fmt.Errorf("assistant message is required")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return StateView{}, err
	}
	defer tx.Rollback()

	conversation, err := loadConversationTx(tx, targetID)
	if err != nil {
		return StateView{}, err
	}

	now := time.Now().UTC()
	message := Message{
		ID:        newID("msg"),
		Role:      "assistant",
		Content:   content,
		CreatedAt: now,
	}
	if err := insertMessageTx(tx, conversation.ID, message); err != nil {
		return StateView{}, err
	}

	conversation.Messages = append(conversation.Messages, message)
	conversation.UpdatedAt = now
	if err := updateConversationTx(tx, conversation); err != nil {
		return StateView{}, err
	}

	if err := tx.Commit(); err != nil {
		return StateView{}, err
	}

	return s.StateView()
}

func (s *Store) ReplaceState(imported AppState) (StateView, error) {
	normalized := normalizeState(imported)
	normalized.Settings.APIKey = ""

	tx, err := s.db.Begin()
	if err != nil {
		return StateView{}, err
	}
	defer tx.Rollback()

	if err := clearStateTx(tx); err != nil {
		return StateView{}, err
	}

	if err := saveSettingsTx(tx, normalized.Settings); err != nil {
		return StateView{}, err
	}

	for _, conversation := range normalized.Conversations {
		if err := insertConversationTx(tx, conversation); err != nil {
			return StateView{}, err
		}
		for _, message := range conversation.Messages {
			if err := insertMessageTx(tx, conversation.ID, message); err != nil {
				return StateView{}, err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return StateView{}, err
	}

	return s.StateView()
}

func (s *Store) initSchema() error {
	statements := []string{
		`PRAGMA foreign_keys = ON;`,
		`PRAGMA busy_timeout = 5000;`,
		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS conversations (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			pinned INTEGER NOT NULL DEFAULT 0,
			archived INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS messages (
			id TEXT PRIMARY KEY,
			conversation_id TEXT NOT NULL,
			role TEXT NOT NULL,
			content TEXT NOT NULL,
			created_at TEXT NOT NULL,
			FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE
		);`,
		`CREATE INDEX IF NOT EXISTS idx_conversations_sort ON conversations (pinned DESC, archived ASC, updated_at DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_messages_conversation_time ON messages (conversation_id, created_at ASC);`,
	}

	for _, statement := range statements {
		if _, err := s.db.Exec(statement); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) ensureDefaultSettings() error {
	settings, err := s.loadSettings()
	if err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := saveSettingsTx(tx, settings); err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Store) migrateLegacyJSON(isNewDatabase bool) error {
	if !isNewDatabase {
		return nil
	}

	legacyPath := filepath.Join(filepath.Dir(s.path), "data.json")
	if filepath.Clean(legacyPath) == filepath.Clean(s.path) {
		return nil
	}

	payload, err := os.ReadFile(legacyPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	if strings.TrimSpace(string(payload)) == "" {
		return nil
	}

	var imported AppState
	if err := json.Unmarshal(payload, &imported); err != nil {
		return err
	}

	normalized := normalizeState(imported)

	if strings.TrimSpace(normalized.Settings.APIKey) != "" {
		if err := s.secretStore.Set(normalized.Settings.APIKey); err != nil {
			return err
		}
	}
	normalized.Settings.APIKey = ""

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := clearStateTx(tx); err != nil {
		return err
	}
	if err := saveSettingsTx(tx, normalized.Settings); err != nil {
		return err
	}
	for _, conversation := range normalized.Conversations {
		if err := insertConversationTx(tx, conversation); err != nil {
			return err
		}
		for _, message := range conversation.Messages {
			if err := insertMessageTx(tx, conversation.ID, message); err != nil {
				return err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	sanitizedPayload, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		return err
	}

	if err := os.WriteFile(legacyPath, sanitizedPayload, 0o644); err != nil {
		return err
	}

	return nil
}

func (s *Store) loadSettings() (Settings, error) {
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return Settings{}, err
	}
	defer rows.Close()

	return scanSettings(rows)
}

func (s *Store) loadConversations() ([]Conversation, error) {
	rows, err := s.db.Query(`
		SELECT
			c.id,
			c.title,
			c.pinned,
			c.archived,
			c.created_at,
			c.updated_at,
			m.id,
			m.role,
			m.content,
			m.created_at
		FROM conversations c
		LEFT JOIN messages m ON m.conversation_id = c.id
		ORDER BY c.pinned DESC, c.archived ASC, c.updated_at DESC, m.created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	conversations := make([]Conversation, 0)
	indexByID := make(map[string]int)

	for rows.Next() {
		var (
			conversationID string
			title          string
			pinned         bool
			archived       bool
			createdAtRaw   string
			updatedAtRaw   string
			messageID      sql.NullString
			role           sql.NullString
			content        sql.NullString
			messageAtRaw   sql.NullString
		)

		if err := rows.Scan(
			&conversationID,
			&title,
			&pinned,
			&archived,
			&createdAtRaw,
			&updatedAtRaw,
			&messageID,
			&role,
			&content,
			&messageAtRaw,
		); err != nil {
			return nil, err
		}

		position, exists := indexByID[conversationID]
		if !exists {
			createdAt, err := parseTime(createdAtRaw)
			if err != nil {
				return nil, err
			}
			updatedAt, err := parseTime(updatedAtRaw)
			if err != nil {
				return nil, err
			}

			conversations = append(conversations, Conversation{
				ID:        conversationID,
				Title:     title,
				Pinned:    pinned,
				Archived:  archived,
				CreatedAt: createdAt,
				UpdatedAt: updatedAt,
				Messages:  []Message{},
			})
			position = len(conversations) - 1
			indexByID[conversationID] = position
		}

		if messageID.Valid {
			createdAt, err := parseTime(messageAtRaw.String)
			if err != nil {
				return nil, err
			}
			conversations[position].Messages = append(conversations[position].Messages, Message{
				ID:        messageID.String,
				Role:      role.String,
				Content:   content.String,
				CreatedAt: createdAt,
			})
		}
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return conversations, nil
}

func loadSettingsTx(tx *sql.Tx) (Settings, error) {
	rows, err := tx.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return Settings{}, err
	}
	defer rows.Close()

	return scanSettings(rows)
}

func scanSettings(rows *sql.Rows) (Settings, error) {
	values := map[string]string{}
	for rows.Next() {
		var key string
		var value string
		if err := rows.Scan(&key, &value); err != nil {
			return Settings{}, err
		}
		values[key] = value
	}

	if err := rows.Err(); err != nil {
		return Settings{}, err
	}

	return normalizeSettings(Settings{
		BaseURL:      values["base_url"],
		Model:        values["model"],
		SystemPrompt: values["system_prompt"],
	}), nil
}

func saveSettingsTx(tx *sql.Tx, settings Settings) error {
	settings = normalizeSettings(settings)
	values := map[string]string{
		"base_url":      settings.BaseURL,
		"model":         settings.Model,
		"system_prompt": settings.SystemPrompt,
	}

	for key, value := range values {
		if _, err := tx.Exec(`
			INSERT INTO settings (key, value)
			VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
		`, key, value); err != nil {
			return err
		}
	}

	return nil
}

func clearStateTx(tx *sql.Tx) error {
	if _, err := tx.Exec(`DELETE FROM messages`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM conversations`); err != nil {
		return err
	}
	return nil
}

func insertConversationTx(tx *sql.Tx, conversation Conversation) error {
	if _, err := tx.Exec(`
		INSERT INTO conversations (id, title, pinned, archived, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, conversation.ID, conversation.Title, conversation.Pinned, conversation.Archived, formatTime(conversation.CreatedAt), formatTime(conversation.UpdatedAt)); err != nil {
		return err
	}

	return nil
}

func updateConversationTx(tx *sql.Tx, conversation Conversation) error {
	result, err := tx.Exec(`
		UPDATE conversations
		SET title = ?, pinned = ?, archived = ?, created_at = ?, updated_at = ?
		WHERE id = ?
	`, conversation.Title, conversation.Pinned, conversation.Archived, formatTime(conversation.CreatedAt), formatTime(conversation.UpdatedAt), conversation.ID)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return fmt.Errorf("conversation not found")
	}

	return nil
}

func insertMessageTx(tx *sql.Tx, conversationID string, message Message) error {
	if _, err := tx.Exec(`
		INSERT INTO messages (id, conversation_id, role, content, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, message.ID, conversationID, message.Role, message.Content, formatTime(message.CreatedAt)); err != nil {
		return err
	}

	return nil
}

func loadConversationTx(tx *sql.Tx, id string) (Conversation, error) {
	var (
		conversation Conversation
		createdAtRaw string
		updatedAtRaw string
	)

	err := tx.QueryRow(`
		SELECT id, title, pinned, archived, created_at, updated_at
		FROM conversations
		WHERE id = ?
	`, id).Scan(
		&conversation.ID,
		&conversation.Title,
		&conversation.Pinned,
		&conversation.Archived,
		&createdAtRaw,
		&updatedAtRaw,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return Conversation{}, fmt.Errorf("conversation not found")
		}
		return Conversation{}, err
	}

	createdAt, err := parseTime(createdAtRaw)
	if err != nil {
		return Conversation{}, err
	}
	updatedAt, err := parseTime(updatedAtRaw)
	if err != nil {
		return Conversation{}, err
	}

	conversation.CreatedAt = createdAt
	conversation.UpdatedAt = updatedAt
	conversation.Messages = []Message{}

	rows, err := tx.Query(`
		SELECT id, role, content, created_at
		FROM messages
		WHERE conversation_id = ?
		ORDER BY created_at ASC
	`, id)
	if err != nil {
		return Conversation{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var message Message
		var createdAtRaw string
		if err := rows.Scan(&message.ID, &message.Role, &message.Content, &createdAtRaw); err != nil {
			return Conversation{}, err
		}
		message.CreatedAt, err = parseTime(createdAtRaw)
		if err != nil {
			return Conversation{}, err
		}
		conversation.Messages = append(conversation.Messages, message)
	}

	if err := rows.Err(); err != nil {
		return Conversation{}, err
	}

	return conversation, nil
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

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

func newID(prefix string) string {
	buffer := make([]byte, 8)
	if _, err := rand.Read(buffer); err == nil {
		return prefix + "_" + hex.EncodeToString(buffer)
	}

	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}
