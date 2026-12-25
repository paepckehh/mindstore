package ocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type llmClient struct {
	baseURL string
	token   string
	model   string
	http    *http.Client
}

func newLLMClient(url, token, model string) *llmClient {
	return &llmClient{
		baseURL: strings.TrimRight(strings.TrimSpace(url), "/"),
		token:   token, model: model,
		http: &http.Client{Timeout: 90 * time.Second},
	}
}

func (c *llmClient) OCR(ctx context.Context, imageData []byte, media string) (string, error) {
	if len(imageData) > 12<<20 {
		return "", errors.New("ocr image too large for llm")
	}
	dataURI := "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(imageData)
	reqBody := map[string]any{
		"model": c.model,
		"messages": []map[string]any{{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "Extrahiere den gesamten sichtbaren Text aus diesem Bild. Gib nur den erkannten Text aus, ohne Erklärungen, ohne Markdown-Codeblöcke."},
				{"type": "image_url", "image_url": map[string]any{"url": dataURI}},
			},
		}},
		"temperature": 0,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("llm ocr status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("llm ocr returned no choices")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}
