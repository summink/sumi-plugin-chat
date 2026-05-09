package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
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
	Stream   bool            `json:"stream,omitempty"`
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

type openAIChatStreamResponse struct {
	Choices []struct {
		Delta struct {
			Content json.RawMessage `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func NewAIClient() *AIClient {
	return &AIClient{
		httpClient: &http.Client{
			Timeout: 0,
		},
	}
}

func (c *AIClient) Chat(ctx context.Context, settings Settings, history []Message) (string, error) {
	settings = normalizeSettings(settings)
	if strings.TrimSpace(settings.APIKey) == "" {
		return "", fmt.Errorf("API key is required")
	}

	resp, err := c.doChatRequest(ctx, settings, history, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	return decodeNonStreamingResponse(resp)
}

func (c *AIClient) StreamChat(ctx context.Context, settings Settings, history []Message, onDelta func(string) error) (string, error) {
	settings = normalizeSettings(settings)
	if strings.TrimSpace(settings.APIKey) == "" {
		return "", fmt.Errorf("API key is required")
	}

	resp, err := c.doChatRequest(ctx, settings, history, true)
	if err != nil {
		return "", err
	}

	if resp.StatusCode >= 400 {
		resp.Body.Close()

		fallbackResp, err := c.doChatRequest(ctx, settings, history, false)
		if err != nil {
			return "", err
		}
		defer fallbackResp.Body.Close()

		content, err := decodeNonStreamingResponse(fallbackResp)
		if err != nil {
			return "", err
		}
		if onDelta != nil && content != "" {
			if err := onDelta(content); err != nil {
				return "", err
			}
		}
		return content, nil
	}
	defer resp.Body.Close()

	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		content, err := decodeNonStreamingResponse(resp)
		if err != nil {
			return "", err
		}
		if onDelta != nil && content != "" {
			if err := onDelta(content); err != nil {
				return "", err
			}
		}
		return content, nil
	}

	return decodeStreamingResponse(resp, onDelta)
}

func (c *AIClient) doChatRequest(ctx context.Context, settings Settings, history []Message, stream bool) (*http.Response, error) {
	body, err := json.Marshal(openAIChatRequest{
		Model:    settings.Model,
		Messages: buildChatMessages(settings, history),
		Stream:   stream,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, buildChatEndpoint(settings.BaseURL), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+settings.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")

	return c.httpClient.Do(req)
}

func buildChatMessages(settings Settings, history []Message) []openAIMessage {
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

	return messages
}

func decodeNonStreamingResponse(resp *http.Response) (string, error) {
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

func decodeStreamingResponse(resp *http.Response, onDelta func(string) error) (string, error) {
	if resp.StatusCode >= 400 {
		return decodeNonStreamingResponse(resp)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var builder strings.Builder
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}

		var chunk openAIChatStreamResponse
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return "", err
		}
		if chunk.Error != nil && strings.TrimSpace(chunk.Error.Message) != "" {
			return "", fmt.Errorf("AI provider error: %s", strings.TrimSpace(chunk.Error.Message))
		}

		for _, choice := range chunk.Choices {
			text, err := extractDeltaText(choice.Delta.Content)
			if err != nil {
				return "", err
			}
			if text == "" {
				continue
			}

			builder.WriteString(text)
			if onDelta != nil {
				if err := onDelta(text); err != nil {
					return "", err
				}
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return "", err
	}

	content := strings.TrimSpace(builder.String())
	if content == "" {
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
	content, err := extractText(raw)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(content), nil
}

func extractDeltaText(raw json.RawMessage) (string, error) {
	return extractText(raw)
}

func extractText(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}

	var stringValue string
	if err := json.Unmarshal(raw, &stringValue); err == nil {
		return stringValue, nil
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
			builder.WriteString(part.Text)
		}
		return builder.String(), nil
	}

	return "", fmt.Errorf("unsupported AI response format")
}
