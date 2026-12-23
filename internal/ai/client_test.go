package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const okBody = `{"choices":[{"message":{"role":"assistant","content":"{\"suggestions\":[{\"title\":\"Heat\",\"type\":\"movie\",\"year\":\"1995\",\"reason\":\"r\"}]}"}}]}`

// recorder serves handler and records every decoded request body.
func recorder(t *testing.T, handler func(n int, body map[string]any, w http.ResponseWriter)) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var (
		mu   sync.Mutex
		reqs []map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		mu.Lock()
		reqs = append(reqs, body)
		n := len(reqs)
		mu.Unlock()
		handler(n, body, w)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func TestSuggestSendsTemperatureForClassicModels(t *testing.T) {
	srv, reqs := recorder(t, func(_ int, _ map[string]any, w http.ResponseWriter) { _, _ = io.WriteString(w, okBody) })
	got, err := New(srv.URL, "k", "gpt-4o").Suggest(t.Context(), "library")
	if err != nil || len(got) != 1 {
		t.Fatalf("Suggest = %v, %v", got, err)
	}
	if temp := (*reqs)[0]["temperature"]; temp != 0.7 {
		t.Errorf("temperature = %v, want 0.7", temp)
	}
}

func TestSuggestOmitsTemperatureForReasoningModels(t *testing.T) {
	for _, model := range []string{"gpt-6.3-astra", "gpt-5.5", "GPT-5.6-sol", "o3-mini", "o4"} {
		srv, reqs := recorder(t, func(_ int, _ map[string]any, w http.ResponseWriter) { _, _ = io.WriteString(w, okBody) })
		if _, err := New(srv.URL, "k", model).Suggest(t.Context(), "library"); err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if _, ok := (*reqs)[0]["temperature"]; ok || len(*reqs) != 1 {
			t.Errorf("%s: sent temperature or retried: %v", model, *reqs)
		}
	}
	for _, model := range []string{"gpt-4o", "gpt-4.1", "gpt-4o-mini", "my-gpt-model"} {
		if !New("u", "k", model).sendsTemperature() {
			t.Errorf("%s should still send a temperature", model)
		}
	}
}

func TestSuggestRetriesWithoutRejectedTemperature(t *testing.T) {
	srv, reqs := recorder(t, func(n int, _ map[string]any, w http.ResponseWriter) {
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"Unsupported value: 'temperature' does not support 0.7 with this model. Only the default (1) value is supported.","param":"temperature","code":"unsupported_value"}}`)
			return
		}
		_, _ = io.WriteString(w, okBody)
	})
	c := New(srv.URL, "k", "unlisted-reasoner")
	if got, err := c.Suggest(t.Context(), "library"); err != nil || len(got) != 1 {
		t.Fatalf("Suggest = %v, %v", got, err)
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(*reqs))
	}
	if _, ok := (*reqs)[1]["temperature"]; ok {
		t.Error("retry still carried a temperature")
	}

	// The rejection is remembered, so the next call needs no retry.
	if _, err := c.Suggest(t.Context(), "library"); err != nil {
		t.Fatal(err)
	}
	if len(*reqs) != 3 {
		t.Errorf("requests = %d, want 3", len(*reqs))
	}
	if _, ok := (*reqs)[2]["temperature"]; ok {
		t.Error("remembered model still got a temperature")
	}
}

func TestSuggestDoesNotRetryOtherErrors(t *testing.T) {
	srv, reqs := recorder(t, func(_ int, _ map[string]any, w http.ResponseWriter) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad deployment"}}`)
	})
	if _, err := New(srv.URL, "k", "gpt-4o").Suggest(t.Context(), "library"); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("err = %v", err)
	}
	if len(*reqs) != 1 {
		t.Errorf("requests = %d, want 1", len(*reqs))
	}
}

func TestPingUsesMaxCompletionTokens(t *testing.T) {
	srv, reqs := recorder(t, func(_ int, _ map[string]any, w http.ResponseWriter) { _, _ = io.WriteString(w, okBody) })
	if err := New(srv.URL, "k", "gpt-6.3-astra").Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	body := (*reqs)[0]
	if body["max_completion_tokens"] != float64(pingCompletionTokens) {
		t.Errorf("max_completion_tokens = %v", body["max_completion_tokens"])
	}
	if _, ok := body["max_tokens"]; ok {
		t.Error("ping must not send max_tokens")
	}
	if _, ok := body["temperature"]; ok {
		t.Error("ping must not send temperature")
	}
}

func TestPingFallsBackToMaxTokensOnOldAPIVersions(t *testing.T) {
	srv, reqs := recorder(t, func(n int, _ map[string]any, w http.ResponseWriter) {
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"Unrecognized request argument supplied: max_completion_tokens. Parameter is not supported."}}`)
			return
		}
		_, _ = io.WriteString(w, okBody)
	})
	if err := New(srv.URL, "k", "gpt-4o").Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(*reqs) != 2 || (*reqs)[1]["max_tokens"] != float64(pingCompletionTokens) {
		t.Errorf("requests = %v", *reqs)
	}
	if _, ok := (*reqs)[1]["max_completion_tokens"]; ok {
		t.Error("fallback still sent max_completion_tokens")
	}
}
