// Package ai is a minimal client for an OpenAI-compatible chat-completions
// endpoint (e.g. Azure AI Foundry). It is used to generate library-based media
// suggestions. Authentication uses the Azure-style "api-key" header.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/daknoblo/MediaManager/internal/httpx"
)

// Suggestion is a single AI-generated recommendation.
type Suggestion struct {
	Title  string `json:"title"`
	Type   string `json:"type"` // "movie" or "series"
	Year   string `json:"year"`
	Reason string `json:"reason"`
}

// Client talks to an OpenAI-compatible chat-completions endpoint.
type Client struct {
	endpoint string
	apiKey   string
	model    string
	http     *http.Client
}

// New creates an AI client. endpoint must be the full chat-completions URL.
func New(endpoint, apiKey, model string) *Client {
	return &Client{
		endpoint: strings.TrimSpace(endpoint),
		apiKey:   strings.TrimSpace(apiKey),
		model:    strings.TrimSpace(model),
		http:     httpx.NewClient(60 * time.Second),
	}
}

const systemPrompt = `You are a media recommendation assistant for a personal Jellyfin library.
Given a summary of the user's existing movies and TV series, recommend new titles
they likely do NOT already own, matching their taste and genres, plus a few popular picks.
Respond with ONLY a JSON object of the form:
{"suggestions":[{"title":"...","type":"movie|series","year":"YYYY","reason":"one short sentence"}]}
Return at most 12 suggestions. Do not include any prose outside the JSON.`

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatRequest omits temperature and token limits unless they are set: reasoning
// models reject a custom temperature and the legacy max_tokens field.
type chatRequest struct {
	Model               string        `json:"model,omitempty"`
	Messages            []chatMessage `json:"messages"`
	Temperature         *float64      `json:"temperature,omitempty"`
	MaxTokens           int           `json:"max_tokens,omitempty"`
	MaxCompletionTokens int           `json:"max_completion_tokens,omitempty"`
}

// pingCompletionTokens is small enough to stay cheap, but leaves reasoning
// models room to finish; with a budget of 1 they can spend it all on reasoning
// and some deployments reject such a tiny limit.
const pingCompletionTokens = 32

// Reasoning models (o-series, GPT-5 and newer) only accept their default
// temperature and answer a custom one with HTTP 400. Known names skip the
// parameter up front; any other model that rejects it is remembered here so
// later calls skip it too. The cache is package level because the client is
// rebuilt from settings for every request.
var (
	reasoningModelRe = regexp.MustCompile(`(^|[/:])(o\d|gpt-[5-9](\.|-|$))`)

	noTemperatureMu sync.RWMutex
	noTemperature   = map[string]bool{}
)

func (c *Client) sendsTemperature() bool {
	m := strings.ToLower(c.model)
	if reasoningModelRe.MatchString(m) {
		return false
	}
	noTemperatureMu.RLock()
	defer noTemperatureMu.RUnlock()
	return !noTemperature[m]
}

func (c *Client) markRejectsTemperature() {
	noTemperatureMu.Lock()
	defer noTemperatureMu.Unlock()
	noTemperature[strings.ToLower(c.model)] = true
}

// rejectedParam reports whether a 400 response complains that the given
// request parameter is unsupported, e.g. "Unsupported value: 'temperature' does
// not support 0.7 with this model. Only the default (1) value is supported."
func rejectedParam(status int, body []byte, param string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(string(body))
	if !strings.Contains(lower, param) {
		return false
	}
	return strings.Contains(lower, "unsupported") || strings.Contains(lower, "not supported")
}

// post sends one chat request and returns the status and (bounded) body.
func (c *Client) post(ctx context.Context, body chatRequest) (int, []byte, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("ai: marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(buf))
	if err != nil {
		return 0, nil, fmt.Errorf("ai: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("api-key", c.apiKey)                 // Azure style
	req.Header.Set("Authorization", "Bearer "+c.apiKey) // OpenAI style (harmless if ignored)

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("ai: request: %w", httpx.SanitizeError(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, nil
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Suggest sends the user prompt and returns parsed suggestions.
func (c *Client) Suggest(ctx context.Context, userPrompt string) ([]Suggestion, error) {
	if c.endpoint == "" || c.apiKey == "" {
		return nil, fmt.Errorf("ai: endpoint or api key not configured")
	}
	reqBody := chatRequest{
		Model: c.model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
	}
	if c.sendsTemperature() {
		t := 0.7
		reqBody.Temperature = &t
	}
	status, body, err := c.post(ctx, reqBody)
	if err != nil {
		return nil, err
	}
	if reqBody.Temperature != nil && rejectedParam(status, body, "temperature") {
		c.markRejectsTemperature()
		slog.Info("ai: model rejects a custom temperature, retrying with its default", "model", c.model)
		reqBody.Temperature = nil
		if status, body, err = c.post(ctx, reqBody); err != nil {
			return nil, err
		}
	}
	if status < 200 || status >= 300 {
		// The endpoint is user-configurable, so the body stays out of the error
		// to avoid reflecting a megabyte of an arbitrary host's response into
		// the suggestions page.
		slog.Debug("ai: endpoint returned an error",
			"status", status, "body", truncate(strings.TrimSpace(string(body)), 512))
		return nil, fmt.Errorf("ai: endpoint returned %d", status)
	}

	var cr chatResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		return nil, fmt.Errorf("ai: decode response: %w", err)
	}
	if cr.Error != nil {
		// Attacker-influenced content when the endpoint is hostile: bound it
		// like the other upstream text before it reaches the suggestions page.
		return nil, fmt.Errorf("ai: %s", truncate(strings.TrimSpace(cr.Error.Message), 256))
	}
	if len(cr.Choices) == 0 {
		return nil, fmt.Errorf("ai: empty response")
	}
	return parseSuggestions(cr.Choices[0].Message.Content)
}

// parseSuggestions leniently extracts the JSON object from the model output.
func parseSuggestions(content string) ([]Suggestion, error) {
	start := strings.IndexByte(content, '{')
	end := strings.LastIndexByte(content, '}')
	if start < 0 || end <= start {
		return nil, fmt.Errorf("ai: no JSON object in response")
	}
	var wrapper struct {
		Suggestions []Suggestion `json:"suggestions"`
	}
	if err := json.Unmarshal([]byte(content[start:end+1]), &wrapper); err != nil {
		return nil, fmt.Errorf("ai: parse suggestions: %w", err)
	}
	return wrapper.Suggestions, nil
}

// Ping verifies that the endpoint is reachable and the credentials are
// accepted, using a minimal request: a one-word prompt with a small completion
// limit that still suffices for reasoning models. It costs a fraction of a cent
// rather than a full suggestion round, so the settings page can check it
// automatically.
//
// Only transport and authentication matter here; whatever the model answers is
// discarded. A model that refuses to answer still proves the endpoint works.
func (c *Client) Ping(ctx context.Context) error {
	if c.endpoint == "" || c.apiKey == "" {
		return fmt.Errorf("ai: endpoint or api key not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	ping := chatRequest{
		Model:               c.model,
		Messages:            []chatMessage{{Role: "user", Content: "ping"}},
		MaxCompletionTokens: pingCompletionTokens,
	}
	status, body, err := c.post(ctx, ping)
	if err != nil {
		return err
	}
	// Older Azure API versions only know max_tokens.
	if rejectedParam(status, body, "max_completion_tokens") {
		ping.MaxCompletionTokens, ping.MaxTokens = 0, pingCompletionTokens
		if status, body, err = c.post(ctx, ping); err != nil {
			return err
		}
	}
	if status < 200 || status >= 300 {
		slog.Debug("ai: ping returned an error",
			"status", status, "body", truncate(strings.TrimSpace(string(body)), 512))
		return fmt.Errorf("ai: endpoint returned %d", status)
	}
	return nil
}

// truncate shortens s to at most n bytes for debug logging.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
