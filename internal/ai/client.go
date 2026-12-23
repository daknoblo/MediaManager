package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daknoblo/MediaManager/internal/httpx"
)

// Reasons a request was not answered. None of them repeats what was sent or
// what the service wrote.
var (
	// ErrNotConfigured reports that no service or model is set up.
	ErrNotConfigured = errors.New("no AI service is configured")
	// ErrDenied reports a refused key or a missing role.
	ErrDenied = errors.New("the AI service refuses access")
	// ErrModel reports a model the service does not have.
	ErrModel = errors.New("the AI service does not know the model")
	// ErrBusy reports exhausted limits.
	ErrBusy = errors.New("the AI service is busy")
	// ErrNotAllowed reports a question that must not be sent (any more).
	ErrNotAllowed = errors.New("the question must not be sent to this AI service")
	// ErrUnavailable reports everything else.
	ErrUnavailable = errors.New("the AI service did not answer")
)

const (
	maxAnswerBytes = 1 << 20
	maxAttempts    = 3
	maxPause       = 30 * time.Second
)

// retryBase is the first pause without a Retry-After header.
var retryBase = 2 * time.Second

const (
	chatPath      = "/chat/completions"
	responsesPath = "/responses"
)

// client asks one model of one endpoint.
type client struct {
	base      *url.URL // without the operation
	operation string   // fixed by the configured address, empty to find out
	model     string
	apiKey    string
	authorize func(*http.Request) error // replaces apiKey
	allowed   func(context.Context) error
	http      *http.Client
}

// newClient accepts the root of an OpenAI-compatible interface as well as the
// full address of one of its operations. Query parameters are kept.
func newClient(endpoint, apiKey, model string) (*client, error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Host == "" {
		return nil, ErrNotConfigured
	}
	c := &client{base: u, model: strings.TrimSpace(model), apiKey: strings.TrimSpace(apiKey), http: httpx.NewClient(0)}
	u.Path = strings.TrimRight(u.Path, "/")
	for _, operation := range []string{chatPath, responsesPath} {
		if root, ok := strings.CutSuffix(u.Path, operation); ok {
			u.Path, c.operation = root, operation
		}
	}
	return c, nil
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type format struct {
	Type string `json:"type"`
}

type textOptions struct {
	Format format `json:"format"`
}

// Neither temperature nor token limits are sent: models disagree about both, and
// every model has sensible defaults.
type chatRequest struct {
	Model          string    `json:"model,omitempty"`
	Messages       []message `json:"messages"`
	ResponseFormat *format   `json:"response_format,omitempty"`
}

type responsesRequest struct {
	Model string       `json:"model,omitempty"`
	Input []message    `json:"input"`
	Store bool         `json:"store"` // the service must not keep the request
	Text  *textOptions `json:"text,omitempty"`
}

// ask returns the text of the answer. With wantJSON the service is told to
// answer in JSON if it supports that.
func (c *client) ask(ctx context.Context, system, user string, wantJSON bool) (string, error) {
	operation := c.operation
	if operation == "" {
		operation = chatPath
	}
	messages := []message{{"system", system}, {"user", user}}
	for {
		status, body, err := c.send(ctx, operation, c.body(operation, messages, wantJSON))
		if err != nil {
			return "", err
		}
		if status >= 200 && status < 300 {
			return answer(operation, body)
		}
		text := strings.ToLower(string(body))
		if wantJSON && (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && aboutFormat(text) {
			wantJSON = false
			continue
		}
		if c.operation == "" && operation == chatPath && (status == http.StatusBadRequest || status == http.StatusNotFound) && responsesOnly(text) {
			operation = responsesPath
			continue
		}
		slog.Debug("ai: request refused", "status", status, "code", errorCode(body))
		reason := ErrUnavailable
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden:
			reason = ErrDenied
		case http.StatusNotFound:
			reason = ErrModel
		case http.StatusTooManyRequests:
			reason = ErrBusy
		}
		return "", fmt.Errorf("%w (HTTP %d)", reason, status)
	}
}

func aboutFormat(text string) bool {
	return strings.Contains(text, "response_format") || strings.Contains(text, "text.format") || strings.Contains(text, "json_object")
}

// responsesOnly recognizes the refusal of models that only exist in the
// Responses API.
func responsesOnly(text string) bool {
	return strings.Contains(text, "operationnotsupported") || strings.Contains(text, "not a chat model") ||
		strings.Contains(text, "responses") && (strings.Contains(text, "chat") || strings.Contains(text, "operation"))
}

func (c *client) body(operation string, messages []message, wantJSON bool) any {
	if operation == responsesPath {
		r := responsesRequest{Model: c.model, Input: messages}
		if wantJSON {
			r.Text = &textOptions{format{"json_object"}}
		}
		return r
	}
	r := chatRequest{Model: c.model, Messages: messages}
	if wantJSON {
		r.ResponseFormat = &format{"json_object"}
	}
	return r
}

// send repeats a request while the service is busy.
func (c *client) send(ctx context.Context, operation string, body any) (int, []byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	for attempt := 1; ; attempt++ {
		status, header, answer, err := c.post(ctx, operation, data)
		if err != nil {
			return 0, nil, err
		}
		busy := status == http.StatusTooManyRequests || status >= 500
		pause := retryBase << (attempt - 1)
		if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds >= 0 {
			pause = time.Duration(min(seconds, 3600)) * time.Second
		}
		deadline, limited := ctx.Deadline()
		if !busy || attempt == maxAttempts || pause > maxPause || (limited && time.Until(deadline) < pause) {
			return status, answer, nil
		}
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(pause):
		}
	}
}

func (c *client) post(ctx context.Context, operation string, data []byte) (int, http.Header, []byte, error) {
	target := *c.base
	target.Path += operation
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(data))
	if err != nil {
		return 0, nil, nil, ErrNotConfigured
	}
	req.Header.Set("Content-Type", "application/json")
	if c.authorize != nil {
		if err := c.authorize(req); err != nil {
			return 0, nil, nil, err
		}
	} else if c.apiKey != "" {
		req.Header.Set("api-key", c.apiKey)                 // Azure style
		req.Header.Set("Authorization", "Bearer "+c.apiKey) // OpenAI style
	}
	if c.allowed != nil {
		if err := c.allowed(ctx); err != nil {
			return 0, nil, nil, err
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, fmt.Errorf("%w: %w", ErrUnavailable, ctx.Err())
		}
		return 0, nil, nil, fmt.Errorf("%w: %w", ErrUnavailable, httpx.SanitizeError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil || len(body) > maxAnswerBytes {
		return 0, nil, nil, fmt.Errorf("%w: unreadable answer", ErrUnavailable)
	}
	return resp.StatusCode, resp.Header, body, nil
}

// errorCode returns the machine-readable part of an error answer for the log.
func errorCode(body []byte) string {
	var failure struct {
		Error struct {
			Code any `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &failure)
	code := fmt.Sprint(failure.Error.Code)
	if len(code) > 60 || strings.ContainsAny(code, " \r\n") {
		return ""
	}
	return code
}

func answer(operation string, body []byte) (string, error) {
	var out struct {
		Choices []struct {
			Message message `json:"message"`
		} `json:"choices"`
		Output []struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("%w: unexpected answer", ErrUnavailable)
	}
	var text strings.Builder
	if operation == chatPath {
		if len(out.Choices) > 0 {
			text.WriteString(out.Choices[0].Message.Content)
		}
	} else {
		for _, item := range out.Output {
			for _, part := range item.Content {
				if part.Type == "output_text" {
					text.WriteString(part.Text)
				}
			}
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", fmt.Errorf("%w: empty answer", ErrUnavailable)
	}
	return text.String(), nil
}

// Decode reads the JSON object in an answer, with or without text around it.
func Decode(text string, out any) error {
	start, end := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}')
	if start < 0 || end <= start || json.Unmarshal([]byte(text[start:end+1]), out) != nil {
		return fmt.Errorf("%w: unexpected answer", ErrUnavailable)
	}
	return nil
}
