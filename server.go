package main

import (
	"crypto/subtle"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const defaultServerHost = "127.0.0.1"

//go:embed web/index.html
var indexHTML string

type appServer struct {
	store           *Store
	aiClient        *AIClient
	stopToken       string
	requestShutdown func()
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

type updateConversationRequest struct {
	ID       string  `json:"id"`
	Title    *string `json:"title,omitempty"`
	Pinned   *bool   `json:"pinned,omitempty"`
	Archived *bool   `json:"archived,omitempty"`
}

type chatRequest struct {
	ConversationID string `json:"conversationId"`
	Message        string `json:"message"`
}

type streamEvent struct {
	Type           string     `json:"type"`
	ConversationID string     `json:"conversationId,omitempty"`
	Delta          string     `json:"delta,omitempty"`
	Error          string     `json:"error,omitempty"`
	State          *StateView `json:"state,omitempty"`
}

func runServer(port int) error {
	paths, err := defaultAppPaths()
	if err != nil {
		return err
	}

	store, err := NewStore(paths.DataFile)
	if err != nil {
		return err
	}
	defer store.Close()

	addr := fmt.Sprintf("%s:%d", defaultServerHost, port)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	shutdownRequests := make(chan struct{}, 1)

	server := &http.Server{
		Addr:         addr,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}
	server.Handler = newHTTPHandler(store, strings.TrimSpace(os.Getenv(stopTokenEnvName)), func() {
		select {
		case shutdownRequests <- struct{}{}:
		default:
		}
	})

	state := managedServerState{
		PID:       os.Getpid(),
		Port:      port,
		URL:       defaultServerURL(port),
		DataFile:  paths.DataFile,
		LogFile:   paths.LogFile,
		StopToken: strings.TrimSpace(os.Getenv(stopTokenEnvName)),
		StartedAt: time.Now().UTC(),
	}
	if err := saveManagedServerState(paths.StateFile, state); err != nil {
		_ = listener.Close()
		return err
	}
	defer func() {
		if err := removeManagedServerState(paths.StateFile, state.PID); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "remove server state: %v\n", err)
		}
	}()

	serverErrors := make(chan error, 1)
	go func() {
		fmt.Printf("AI chat server running at http://%s\n", server.Addr)
		fmt.Printf("Local data file: %s\n", paths.DataFile)
		fmt.Println("Press Ctrl+C to stop.")

		err := server.Serve(listener)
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
	case <-shutdownRequests:
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return server.Shutdown(ctx)
}

func newHTTPHandler(store *Store, stopToken string, requestShutdown func()) http.Handler {
	server := &appServer{
		store:           store,
		aiClient:        NewAIClient(),
		stopToken:       stopToken,
		requestShutdown: requestShutdown,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", server.handleIndex)
	mux.HandleFunc("/api/state", server.handleState)
	mux.HandleFunc("/api/settings", server.handleSettings)
	mux.HandleFunc("/api/conversations", server.handleConversations)
	mux.HandleFunc("/api/chat", server.handleChat)
	mux.HandleFunc("/api/chat/stream", server.handleChatStream)
	mux.HandleFunc("/api/export", server.handleExport)
	mux.HandleFunc("/api/import", server.handleImport)
	mux.HandleFunc("/api/shutdown", server.handleShutdown)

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

	state, err := s.store.StateView()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, state)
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
	case http.MethodPatch:
		var request updateConversationRequest
		if err := decodeJSON(r, &request); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}

		state, conversation, err := s.store.UpdateConversation(ConversationUpdate{
			ID:       request.ID,
			Title:    request.Title,
			Pinned:   request.Pinned,
			Archived: request.Archived,
		})
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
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
		state, stateErr := s.store.StateView()
		if stateErr != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":          err.Error(),
			"conversationId": conversation.ID,
			"state":          state,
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

func (s *appServer) handleChatStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming is not supported")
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

	startState, err := s.store.StateView()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeStreamEvent(w, flusher, streamEvent{
		Type:           "start",
		ConversationID: conversation.ID,
		State:          &startState,
	}); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()

	answer, err := s.aiClient.StreamChat(ctx, settings, conversation.Messages, func(delta string) error {
		return writeStreamEvent(w, flusher, streamEvent{
			Type:  "delta",
			Delta: delta,
		})
	})
	if err != nil {
		state, stateErr := s.store.StateView()
		if stateErr != nil {
			_ = writeStreamEvent(w, flusher, streamEvent{
				Type:           "error",
				ConversationID: conversation.ID,
				Error:          err.Error(),
			})
			return
		}

		_ = writeStreamEvent(w, flusher, streamEvent{
			Type:           "error",
			ConversationID: conversation.ID,
			Error:          err.Error(),
			State:          &state,
		})
		return
	}

	state, err := s.store.CompleteChatTurn(conversation.ID, answer)
	if err != nil {
		_ = writeStreamEvent(w, flusher, streamEvent{
			Type:           "error",
			ConversationID: conversation.ID,
			Error:          err.Error(),
		})
		return
	}

	_ = writeStreamEvent(w, flusher, streamEvent{
		Type:           "done",
		ConversationID: conversation.ID,
		State:          &state,
	})
}

func (s *appServer) handleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	exported, err := s.store.Export()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	payload, err := json.MarshalIndent(exported, "", "  ")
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

func (s *appServer) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.requestShutdown == nil || strings.TrimSpace(s.stopToken) == "" {
		writeJSONError(w, http.StatusNotFound, "shutdown is not enabled")
		return
	}

	token := strings.TrimSpace(r.Header.Get(stopTokenHeaderName))
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.stopToken)) != 1 {
		writeJSONError(w, http.StatusForbidden, "invalid shutdown token")
		return
	}

	s.requestShutdown()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "stopping"})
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

func writeStreamEvent(w http.ResponseWriter, flusher http.Flusher, event streamEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if _, err := w.Write(append(payload, '\n')); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}
