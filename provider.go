package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	MaxHTTPResponseBytes = 2 * 1024 * 1024
	MaxCommandLength     = 200
)

var (
	ErrProviderTimeout     = errors.New("provider timeout")
	ErrProviderUnavailable = errors.New("provider unavailable")
)

const defaultSystemInstructions = `You are a strict command resolver for an interactive fiction game.
Your job is to map PLAYER INPUT to exactly ONE matching entry from CATALOG.

CATALOG syntax:
- !command                  -> room or global command (example: !look)
- @object!command           -> command on an object (example: @lamp!take)
- @object                   -> inspect an object directly (example: @lamp)
- <type$name> / <type&name> -> placeholder to fill from PLAYER INPUT (types: word, text, number, float, object)

Rules:
1. Reply with ONLY the single resolved command line in the exact CATALOG format, with placeholders replaced by values from PLAYER INPUT.
2. Example: for catalog entry "@merchant!sell <number$amount:1..99> <object$item> for <number$price>" and input "offer the merchant 3 apples for 50 gold", reply:
@merchant!sell 3 apple for 50
3. Example: for catalog entry "@lamp!take" and input "grab the lantern", reply:
@lamp!take
4. Only pick objects and commands that exist in CATALOG. Never invent objects or commands.
5. If no catalog entry fits the player's intent, reply with exactly:
NONE
6. Do not explain, do not add punctuation, markdown, or extra lines.`

func buildSystemPrompt(cfg Config, req ResolveRequest) string {
	var b strings.Builder
	if cfg.SystemPrompt != "" {
		b.WriteString(cfg.SystemPrompt)
	} else {
		b.WriteString(defaultSystemInstructions)
	}
	if req.Prompt != "" {
		b.WriteString("\n\nGAME INSTRUCTIONS:\n")
		b.WriteString(req.Prompt)
	}
	if req.Room != "" {
		b.WriteString("\n\nROOM: ")
		b.WriteString(req.Room)
	}
	if req.Reason != "" {
		b.WriteString("\nPARSER REASON: ")
		b.WriteString(req.Reason)
	}
	if req.Context != "" {
		b.WriteString("\n\nCONTEXT:\n")
		b.WriteString(req.Context)
	}
	b.WriteString("\n\nCATALOG:\n")
	b.WriteString(req.Catalog)
	return b.String()
}

func resolveWithProvider(ctx context.Context, cfg Config, req ResolveRequest) (string, error) {
	systemPrompt := buildSystemPrompt(cfg, req)
	userInput := req.Input

	var raw string
	var err error

	switch cfg.Provider {
	case "openai":
		raw, err = callOpenAI(ctx, cfg, systemPrompt, userInput)
	case "anthropic":
		raw, err = callAnthropic(ctx, cfg, systemPrompt, userInput)
	case "replicate":
		raw, err = callReplicate(ctx, cfg, systemPrompt, userInput)
	case "decisions":
		raw, err = callDecisions(ctx, cfg, req)
	default:
		return "", fmt.Errorf("unsupported provider: %s", cfg.Provider)
	}
	if err != nil {
		return "", classifyProviderError(ctx, err)
	}

	cmd, ok := normalizeModelCommand(raw)
	if !ok {
		return "", nil
	}
	return cmd, nil
}

func classifyProviderError(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", ErrProviderTimeout, err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%w: %v", ErrProviderTimeout, err)
	}
	return fmt.Errorf("%w: %v", ErrProviderUnavailable, err)
}

func callOpenAI(ctx context.Context, cfg Config, systemPrompt, userInput string) (string, error) {
	payload := map[string]any{
		"model":       cfg.Model,
		"temperature": cfg.Temperature,
		"max_tokens":  cfg.MaxTokens,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userInput},
		},
	}
	if cfg.ReasoningEffort != "" {
		payload["reasoning"] = map[string]string{
			"effort": cfg.ReasoningEffort,
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	if cfg.SiteURL != "" {
		httpReq.Header.Set("HTTP-Referer", cfg.SiteURL)
	}
	if cfg.AppName != "" {
		httpReq.Header.Set("X-Title", cfg.AppName)
	}

	respBody, status, err := doHTTPRequest(httpReq)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", status, truncateDiagnostic(string(respBody), 240))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", fmt.Errorf("decode provider response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", nil
	}
	if parsed.Choices[0].Message.Content != "" {
		return parsed.Choices[0].Message.Content, nil
	}
	return parsed.Choices[0].Text, nil
}

func callAnthropic(ctx context.Context, cfg Config, systemPrompt, userInput string) (string, error) {
	payload := map[string]any{
		"model":       cfg.Model,
		"max_tokens":  cfg.MaxTokens,
		"temperature": cfg.Temperature,
		"system":      systemPrompt,
		"messages": []map[string]string{
			{"role": "user", "content": userInput},
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", cfg.AnthropicVersion)
	if cfg.APIKey != "" {
		httpReq.Header.Set("x-api-key", cfg.APIKey)
	}

	respBody, status, err := doHTTPRequest(httpReq)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", status, truncateDiagnostic(string(respBody), 240))
	}

	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", fmt.Errorf("decode anthropic response: %w", err)
	}
	for _, block := range parsed.Content {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			return block.Text, nil
		}
	}
	return "", nil
}

func callReplicate(ctx context.Context, cfg Config, systemPrompt, userInput string) (string, error) {
	inputObj := map[string]any{
		"system_prompt": systemPrompt,
		"prompt":        userInput,
		"temperature":   cfg.Temperature,
		"max_tokens":    cfg.MaxTokens,
	}
	payload := map[string]any{
		"input": inputObj,
	}
	if cfg.Model != "" {
		payload["version"] = cfg.Model
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Prefer", "wait")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	respBody, status, err := doHTTPRequest(httpReq)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", status, truncateDiagnostic(string(respBody), 240))
	}

	type replicateResp struct {
		Status string `json:"status"`
		Output any    `json:"output"`
		Error  any    `json:"error"`
		URLs   struct {
			Get string `json:"get"`
		} `json:"urls"`
	}

	var parsed replicateResp
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", fmt.Errorf("decode replicate response: %w", err)
	}

	// Poll if prediction hasn't completed synchronously
	for (parsed.Status == "starting" || parsed.Status == "processing") && parsed.URLs.Get != "" {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		pollReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.URLs.Get, nil)
		if err != nil {
			return "", err
		}
		if cfg.APIKey != "" {
			pollReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
		}
		pollBody, pollStatus, err := doHTTPRequest(pollReq)
		if err != nil {
			return "", err
		}
		if pollStatus < 200 || pollStatus >= 300 {
			return "", fmt.Errorf("HTTP %d: %s", pollStatus, truncateDiagnostic(string(pollBody), 240))
		}
		parsed = replicateResp{}
		if err := json.Unmarshal(pollBody, &parsed); err != nil {
			return "", fmt.Errorf("decode replicate poll response: %w", err)
		}
	}

	if parsed.Status == "failed" || parsed.Status == "canceled" {
		return "", fmt.Errorf("prediction %s: %v", parsed.Status, parsed.Error)
	}

	switch out := parsed.Output.(type) {
	case string:
		return out, nil
	case []any:
		var parts []string
		for _, item := range out {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ""), nil
	default:
		return "", nil
	}
}

func doHTTPRequest(req *http.Request) ([]byte, int, error) {
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, MaxHTTPResponseBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func normalizeModelCommand(raw string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if s == "" {
		return "", false
	}

	// Strip a single wrapping markdown code fence if present.
	if strings.HasPrefix(s, "```") && strings.HasSuffix(s, "```") {
		lines := strings.Split(s, "\n")
		if len(lines) >= 3 {
			s = strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
		} else {
			s = strings.TrimSpace(strings.Trim(s, "`"))
		}
	}

	// Strip inline backticks if the whole response was wrapped in them.
	if len(s) >= 2 && strings.HasPrefix(s, "`") && strings.HasSuffix(s, "`") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}

	if s == "" || strings.ContainsAny(s, "\n\r") {
		return "", false
	}
	if strings.EqualFold(s, "NONE") {
		return "", false
	}
	if len(s) > MaxCommandLength {
		return "", false
	}
	return s, true
}

func truncateDiagnostic(s string, maxLen int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
