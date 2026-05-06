package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const defaultServerHost = "127.0.0.1"

//go:embed web/index.html
var indexHTML string

type appServer struct {
	store    *Store
	aiClient *AIClient
}

type settingsUpdateRequest struct {
	APIKey       string `json:"apiKey"`
	BaseURL      string `json:"baseUrl"`
	Model        string `json:"model"`
	SystemPrompt string `json:"systemPrompt"`
	ClearAPIKey  bool   `json:"clearApiKey"`
}

type createConversationRequest struct {
	Title string `json:"title"`
}

type chatRequest struct {
	ConversationID string `json:"conversationId"`
	Message        string `json:"message"`
}

func runServer(port int) error {
	dataFile, err := defaultDataFile()
	if err != nil {
		return err
	}

	store, err := NewStore(dataFile)
	if err != nil {
		return err
	}

	server := &http.Server{
		Addr:         fmt.Sprintf("%s:%d", defaultServerHost, port),
		Handler:      newHTTPHandler(store),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 120 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	serverErrors := make(chan error, 1)
	go func() {
		fmt.Printf("AI chat server running at http://%s\n", server.Addr)
		fmt.Printf("Local data file: %s\n", dataFile)
		fmt.Println("Press Ctrl+C to stop.")

		err := server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
			return
		}
		close(serverErrors)
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	select {
	case err, ok := <-serverErrors:
		if !ok {
			return nil
		}
		return err
	case <-signals:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(ctx)
	}
}

func defaultDataFile() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	appDir := filepath.Join(configDir, "sumi-plugin-chat")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return "", err
	}

	return filepath.Join(appDir, "data.json"), nil
}

func newHTTPHandler(store *Store) http.Handler {
	server := &appServer{
		store:    store,
		aiClient: NewAIClient(),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", server.handleIndex)
	mux.HandleFunc("/api/state", server.handleState)
	mux.HandleFunc("/api/settings", server.handleSettings)
	mux.HandleFunc("/api/conversations", server.handleConversations)
	mux.HandleFunc("/api/chat", server.handleChat)
	mux.HandleFunc("/api/export", server.handleExport)
	mux.HandleFunc("/api/import", server.handleImport)

	return mux
}

func (s *appServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}

func (s *appServer) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	writeJSON(w, http.StatusOK, s.store.StateView())
}

func (s *appServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var request settingsUpdateRequest
	if err := decodeJSON(r, &request); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	state, err := s.store.UpdateSettings(SettingsUpdate{
		APIKey:       &request.APIKey,
		ClearAPIKey:  request.ClearAPIKey,
		BaseURL:      &request.BaseURL,
		Model:        &request.Model,
		SystemPrompt: &request.SystemPrompt,
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, state)
}

func (s *appServer) handleConversations(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var request createConversationRequest
		if err := decodeJSON(r, &request); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}

		state, conversation, err := s.store.CreateConversation(request.Title)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}

		writeJSON(w, http.StatusCreated, map[string]any{
			"conversationId": conversation.ID,
			"state":          state,
		})
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		state, err := s.store.DeleteConversation(id)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}

		writeJSON(w, http.StatusOK, state)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *appServer) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var request chatRequest
	if err := decodeJSON(r, &request); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	conversation, settings, err := s.store.BeginChatTurn(request.ConversationID, request.Message)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()

	answer, err := s.aiClient.Chat(ctx, settings, conversation.Messages)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":          err.Error(),
			"conversationId": conversation.ID,
			"state":          s.store.StateView(),
		})
		return
	}

	state, err := s.store.CompleteChatTurn(conversation.ID, answer)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"conversationId": conversation.ID,
		"state":          state,
	})
}

func (s *appServer) handleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	payload, err := json.MarshalIndent(s.store.Export(), "", "  ")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	filename := "sumi-plugin-chat-backup-" + strconv.FormatInt(time.Now().UTC().Unix(), 10) + ".json"
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	_, _ = w.Write(payload)
}

func (s *appServer) handleImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var imported AppState
	if err := decodeJSON(r, &imported); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	state, err := s.store.ReplaceState(imported)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, state)
}

func decodeJSON(r *http.Request, target any) error {
	defer r.Body.Close()

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}

	var trailing struct{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("request body must contain a single JSON object")
	}

	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{
		"error": strings.TrimSpace(message),
	})
}
