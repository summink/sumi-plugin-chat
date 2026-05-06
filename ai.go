package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type AIClient struct {
	httpClient *http.Client
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIChatRequest struct {
	Model    string          `json:"model"`
	Messages []openAIMessage `json:"messages"`
}

type openAIChatResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func NewAIClient() *AIClient {
	return &AIClient{
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
	}
}

func (c *AIClient) Chat(ctx context.Context, settings Settings, history []Message) (string, error) {
	settings = normalizeSettings(settings)
	if strings.TrimSpace(settings.APIKey) == "" {
		return "", fmt.Errorf("API key is required")
	}

	messages := make([]openAIMessage, 0, len(history)+1)
	if strings.TrimSpace(settings.SystemPrompt) != "" {
		messages = append(messages, openAIMessage{
			Role:    "system",
			Content: settings.SystemPrompt,
		})
	}

	for _, message := range history {
		role := normalizeRole(message.Role)
		if role == "" {
			continue
		}
		messages = append(messages, openAIMessage{
			Role:    role,
			Content: strings.TrimSpace(message.Content),
		})
	}

	body, err := json.Marshal(openAIChatRequest{
		Model:    settings.Model,
		Messages: messages,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, buildChatEndpoint(settings.BaseURL), bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	req.Header.Set("Authorization", "Bearer "+settings.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	var payload openAIChatResponse
	if err := json.Unmarshal(respBody, &payload); err != nil {
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("AI provider error (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		}
		return "", err
	}

	if resp.StatusCode >= 400 {
		if payload.Error != nil && strings.TrimSpace(payload.Error.Message) != "" {
			return "", fmt.Errorf("AI provider error (%d): %s", resp.StatusCode, strings.TrimSpace(payload.Error.Message))
		}
		return "", fmt.Errorf("AI provider error (%d)", resp.StatusCode)
	}

	if len(payload.Choices) == 0 {
		return "", fmt.Errorf("AI provider returned no choices")
	}

	content, err := extractResponseText(payload.Choices[0].Message.Content)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("AI provider returned empty content")
	}

	return content, nil
}

func buildChatEndpoint(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(trimmed, "/chat/completions") {
		return trimmed
	}
	return trimmed + "/chat/completions"
}

func extractResponseText(raw json.RawMessage) (string, error) {
	var stringValue string
	if err := json.Unmarshal(raw, &stringValue); err == nil {
		return strings.TrimSpace(stringValue), nil
	}

	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var builder strings.Builder
		for _, part := range parts {
			if strings.TrimSpace(part.Text) == "" {
				continue
			}
			if builder.Len() > 0 {
				builder.WriteString("\n")
			}
			builder.WriteString(strings.TrimSpace(part.Text))
		}
		if builder.Len() > 0 {
			return builder.String(), nil
		}
	}

	return "", fmt.Errorf("unsupported AI response format")
}
