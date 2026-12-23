package foundry

import (
	"testing"
)

func TestSupportsTextFiltersUnusableDeployments(t *testing.T) {
	succeeded := func(d Deployment) Deployment {
		d.ProvisioningState = "Succeeded"
		return d
	}
	cases := []struct {
		name string
		d    Deployment
		want bool
	}{
		{"openai chat model", Deployment{Name: "gpt", ModelName: "gpt-4o", ModelFormat: "OpenAI"}, true},
		{"dated model name", Deployment{ModelName: "gpt-4o-2024-08-06", ModelFormat: "OpenAI"}, true},
		{"gpt-5.5", Deployment{ModelName: "gpt-5.5", ModelFormat: "OpenAI"}, true},
		{"gpt-5.6 sol", Deployment{ModelName: "gpt-5.6-sol", ModelFormat: "OpenAI"}, true},
		{"gpt-6.3 astra dated", Deployment{ModelName: "gpt-6.3-astra", ModelVersion: "2026-12-11", ModelFormat: "OpenAI"}, true},
		{"gpt-6.2 astra with date in name", Deployment{ModelName: "gpt-6.2-astra-2026-10-01", ModelFormat: "OpenAI"}, true},
		{"gpt-chat-latest", Deployment{ModelName: "gpt-chat-latest", ModelFormat: "OpenAI"}, true},
		{"model router", Deployment{ModelName: "model-router", ModelFormat: "OpenAI"}, true},
		{"known publisher pair", Deployment{ModelName: "mistral-large", ModelFormat: "Mistral AI"}, true},
		{"embedding model", Deployment{ModelName: "text-embedding-3-large", ModelFormat: "OpenAI"}, false},
		{"image model", Deployment{ModelName: "dall-e-3", ModelFormat: "OpenAI"}, false},
		{"audio model", Deployment{ModelName: "whisper", ModelFormat: "OpenAI"}, false},
		{"instruct completion model", Deployment{ModelName: "gpt-35-turbo-instruct", ModelFormat: "OpenAI"}, false},
		{"a model released after this version", Deployment{ModelName: "gpt-7-nova", ModelFormat: "OpenAI"}, true},
		{"a new model of another publisher", Deployment{ModelName: "grok-9", ModelFormat: "xAI"}, true},
		{"a model for the Responses API only", Deployment{ModelName: "gpt-6-pro", ModelFormat: "OpenAI",
			Capabilities: map[string]string{"chatCompletion": "false", "responses": "true"}}, true},
		{"anthropic format", Deployment{ModelName: "claude-3", ModelFormat: "Anthropic"}, false},
		{"missing format", Deployment{ModelName: "gpt-4o"}, false},
		{"batch sku", Deployment{ModelName: "gpt-4o", ModelFormat: "OpenAI", SKU: "GlobalBatch"}, false},
		{"batch only capability", Deployment{ModelName: "gpt-4o", ModelFormat: "OpenAI",
			Capabilities: map[string]string{"batchOnly": "true"}}, false},
		{"chat completion disabled", Deployment{ModelName: "gpt-4o", ModelFormat: "OpenAI",
			Capabilities: map[string]string{"chatCompletion": "false"}}, false},
		{"unknown model with chat capability", Deployment{ModelName: "brand-new-llm", ModelFormat: "OpenAI",
			Capabilities: map[string]string{"chatCompletion": "true"}}, true},
		{"unknown model without evidence", Deployment{ModelName: "brand-new-llm", ModelFormat: "acme"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := succeeded(tc.d).SupportsText(); got != tc.want {
				t.Errorf("SupportsText() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSupportsTextRequiresSucceededState(t *testing.T) {
	d := Deployment{ModelName: "gpt-4o", ModelFormat: "OpenAI", ProvisioningState: "Creating"}
	if d.SupportsText() {
		t.Fatal("a deployment that is not provisioned must not be selectable")
	}
}

func TestAutomaticChoicePrefersTheNewestFullModel(t *testing.T) {
	pick := func(models ...string) string {
		var s Snapshot
		for _, m := range models {
			s.Deployments = append(s.Deployments, Deployment{Name: m, ModelName: m})
		}
		best, _ := s.Best()
		return best.Name
	}
	for want, models := range map[string][]string{
		"gpt-6.3-astra": {"gpt-4o", "gpt-6.3-astra", "gpt-5.4-mini", "gpt-6-astra", "mistral-large", "o3"},
		"gpt-9":         {"gpt-9", "gpt-6.3-astra", "gpt-9-nano"},
		"model-router":  {"gpt-6.3-astra", "model-router"},
		"gpt-4o":        {"gpt-35-turbo", "gpt-4o", "gpt-4o-mini"},
	} {
		if got := pick(models...); got != want {
			t.Errorf("of %v, %s was chosen instead of %s", models, got, want)
		}
	}
	if _, ok := (Snapshot{}).Best(); ok {
		t.Error("nothing to choose from")
	}
}

func TestIdentityConfigured(t *testing.T) {
	if (Identity{}).Configured() {
		t.Fatal("an empty identity must not enable Foundry mode")
	}
	if (Identity{TenantID: "  "}).Configured() {
		t.Fatal("whitespace must not enable Foundry mode")
	}
	if !(Identity{ClientSecret: "s"}).Configured() {
		t.Fatal("a partial identity must enable Foundry mode so its error is shown")
	}
}
