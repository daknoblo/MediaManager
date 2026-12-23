// Package foundry discovers OpenAI-compatible text deployments in
// Azure AI Foundry (Cognitive Services) using an explicit Entra client-secret
// identity. The configured account is the anchor: the OpenAI and AI Services
// accounts of its resource group are discovered as well, each with its own
// inference endpoint, so a deployment in a neighbouring account or region needs
// no further configuration. The package never sends inference requests itself.
package foundry

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Identity is the service principal that may read the Foundry account. The
// client secret is supplied through the environment and never persisted.
type Identity struct {
	ResourceID   string
	TenantID     string
	ClientID     string
	ClientSecret string `json:"-"`
}

// Configured reports whether any identity field was supplied at all, which is
// what switches the application into Foundry mode.
func (i Identity) Configured() bool {
	return strings.TrimSpace(i.ResourceID) != "" || strings.TrimSpace(i.TenantID) != "" ||
		strings.TrimSpace(i.ClientID) != "" || strings.TrimSpace(i.ClientSecret) != ""
}

// Names of the environment variables the identity comes from.
const (
	EnvResourceID   = "AZURE_RESOURCE_ID"
	EnvTenantID     = "AZURE_TENANT_ID"
	EnvClientID     = "AZURE_CLIENT_ID"
	EnvClientSecret = "AZURE_CLIENT_SECRET" //nolint:gosec // a name, not a secret
)

// IdentityFromEnv reads the identity from the environment.
func IdentityFromEnv(getenv func(string) string) Identity {
	return Identity{ResourceID: getenv(EnvResourceID), TenantID: getenv(EnvTenantID), ClientID: getenv(EnvClientID), ClientSecret: getenv(EnvClientSecret)}
}

// Missing names the variables that are not set.
func (i Identity) Missing() []string {
	var out []string
	for _, v := range []struct{ name, value string }{
		{EnvResourceID, i.ResourceID}, {EnvTenantID, i.TenantID}, {EnvClientID, i.ClientID}, {EnvClientSecret, i.ClientSecret},
	} {
		if strings.TrimSpace(v.value) == "" {
			out = append(out, v.name)
		}
	}
	return out
}

// Problems that stop discovery. The interface explains them.
const (
	ProblemIdentity = "identity"       // a variable has the wrong form
	ProblemSignIn   = "sign_in"        // Entra refuses the identity
	ProblemReader   = "reader_missing" // no Reader role on the resource
	ProblemNotFound = "not_found"      // the resource does not exist
	ProblemFailed   = "failed"         // Azure is unreachable or busy
)

// Problem classifies an error of a discovery.
func Problem(err error) string {
	var signIn signInError
	var status statusError
	var identity identityError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &signIn):
		if retryable(signIn.status) {
			return ProblemFailed
		}
		return ProblemSignIn
	case errors.As(err, &status):
		switch status.status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return ProblemReader
		case http.StatusNotFound:
			return ProblemNotFound
		}
	case errors.As(err, &identity):
		return ProblemIdentity
	}
	return ProblemFailed
}

// identityError reports variables with an impossible value.
type identityError struct{ error }

// Account is one Cognitive Services account whose deployments were read. Every
// account has its own inference endpoint, which can live in another region.
type Account struct {
	ResourceID string `json:"resource_id"`
	Name       string `json:"name"`
	Location   string `json:"location,omitempty"`
	Endpoint   string `json:"endpoint"`
	// Anchor marks the account named by the configured resource ID.
	Anchor      bool         `json:"anchor"`
	Deployments []Deployment `json:"-"`
}

// Warning is a non-fatal discovery problem. The code lets the UI show it in the
// user's language; the message is the English fallback.
type Warning struct {
	Code    string `json:"code"`
	Account string `json:"account,omitempty"`
	Message string `json:"message"`
}

// Warning codes.
const (
	// WarnGroupDenied: the resource group could not be listed, usually because
	// the identity lacks Reader on it.
	WarnGroupDenied = "group_denied"
	// WarnGroupFailed: listing the resource group failed for another reason.
	WarnGroupFailed = "group_failed"
	// WarnAccountFailed: one account could not be read.
	WarnAccountFailed = "account_failed"
	// WarnAccountStale: an account's last known deployments are shown because
	// reading it failed.
	WarnAccountStale = "account_stale"
	// WarnTimeout: discovery stopped at its time limit.
	WarnTimeout = "timeout"
)

// Snapshot is one successful discovery result. The anchor account named by the
// resource ID is always present; the other OpenAI and AI Services accounts of
// its resource group follow when the identity may list the group.
type Snapshot struct {
	// ResourceID and Endpoint describe the anchor account.
	ResourceID string    `json:"resource_id"`
	Endpoint   string    `json:"endpoint"`
	Accounts   []Account `json:"accounts"`
	// Deployments lists the chat deployments of every account, each tagged with
	// its account.
	Deployments []Deployment `json:"deployments"`
	Warnings    []Warning    `json:"warnings,omitempty"`
	RefreshedAt time.Time    `json:"refreshed_at"`
}

// Deployment is a single model deployment of an account. Its name is unique
// only together with its account.
type Deployment struct {
	Name     string `json:"name"`
	Account  string `json:"account"`
	Location string `json:"location,omitempty"`
	// ModelName is the underlying model, which may differ from the deployment name.
	ModelName         string            `json:"model_name"`
	ModelFormat       string            `json:"model_format"`
	ModelVersion      string            `json:"model_version"`
	ProvisioningState string            `json:"-"`
	SKU               string            `json:"-"`
	Capabilities      map[string]string `json:"-"`
}

// account returns the account with the given name, ignoring case.
func (s Snapshot) account(name string) (Account, bool) {
	for _, a := range s.Accounts {
		if strings.EqualFold(a.Name, name) {
			return a, true
		}
	}
	return Account{}, false
}

func (a Account) find(name string) (Deployment, bool) {
	for _, d := range a.Deployments {
		if d.Name == name {
			return d, true
		}
	}
	return Deployment{}, false
}

// Resolve maps a stored selection to the account that serves it and reports
// whether the catalog lists the deployment. A selection without an account
// (stored before accounts were tracked) belongs to the anchor account, or else
// to the only account that has a deployment of that name. A deployment that no
// account lists falls back to the anchor so a stale catalog never blocks a
// valid choice; only an account the group does not contain is an error.
func (s Snapshot) Resolve(account, name string) (Account, Deployment, bool, error) {
	account, name = strings.TrimSpace(account), strings.TrimSpace(name)
	if account != "" {
		a, ok := s.account(account)
		if !ok {
			return Account{}, Deployment{}, false, fmt.Errorf(
				"the Azure account %q of the selected deployment was not found; reload the deployments in the settings", account)
		}
		d, listed := a.find(name)
		return a, d, listed, nil
	}
	var anchor Account
	var others []Account
	for _, a := range s.Accounts {
		if a.Anchor {
			anchor = a
		} else {
			others = append(others, a)
		}
	}
	if d, ok := anchor.find(name); ok {
		return anchor, d, true, nil
	}
	var found []Account
	var deployment Deployment
	for _, a := range others {
		if d, ok := a.find(name); ok {
			found, deployment = append(found, a), d
		}
	}
	switch len(found) {
	case 1:
		return found[0], deployment, true, nil
	case 0:
		return anchor, Deployment{}, false, nil
	}
	return Account{}, Deployment{}, false, fmt.Errorf(
		"several Azure accounts have a deployment named %q; select it again in the settings", name)
}

// publishers serve their models through the OpenAI-compatible interface.
// Anthropic models have an interface of their own.
var publishers = map[string]bool{
	"openai": true, "deepseek": true, "microsoft": true, "meta": true, "mistral": true, "mistralai": true,
	"cohere": true, "xai": true, "moonshotai": true, "alibaba": true, "qwen": true, "openaioss": true,
}

// otherKinds are parts of model names that never belong to a text model. New
// text models are accepted by default, so a list of their names is not needed.
var otherKinds = []string{"embedding", "embed", "rerank", "image", "dall-e", "flux", "audio", "realtime", "transcri", "whisper", "tts",
	"sora", "video", "moderation", "ocr", "claude", "computer-use", "-instruct-v0", "turbo-instruct", "babbage", "davinci"}

func capabilityKey(s string) string {
	return strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(s)))
}

// capability reports what Azure says about a capability: whether it is named at
// all and whether it is switched on.
func (d Deployment) capability(names ...string) (present, enabled bool) {
	for key, value := range d.Capabilities {
		for _, name := range names {
			if capabilityKey(key) == name {
				present = true
				enabled = enabled || strings.EqualFold(strings.TrimSpace(value), "true")
			}
		}
	}
	return present, enabled
}

// SupportsText reports whether the deployment can answer a text request, through
// chat completions or through the Responses API. Models nobody has heard of yet
// count as suitable unless Azure or their kind says otherwise.
func (d Deployment) SupportsText() bool {
	if !strings.EqualFold(d.ProvisioningState, "Succeeded") || strings.Contains(strings.ToLower(d.SKU), "batch") {
		return false
	}
	model := strings.ToLower(strings.TrimSpace(d.ModelName))
	if model == "" {
		return false
	}
	if _, only := d.capability("batchonly"); only {
		return false
	}
	for _, kind := range otherKinds {
		if strings.Contains(model, kind) {
			return false
		}
	}
	chatNamed, chat := d.capability("chatcompletion", "chatcompletions")
	responsesNamed, responses := d.capability("responses")
	if chat || responses {
		return !strings.Contains(capabilityKey(d.ModelFormat), "anthropic")
	}
	if chatNamed || responsesNamed {
		return false
	}
	return publishers[capabilityKey(d.ModelFormat)]
}

var version = regexp.MustCompile(`(\d+)(?:\.(\d+))?`)

// rank orders models for the automatic choice: the router first, then the
// highest version, full models before their small variants.
func (d Deployment) rank() [4]int {
	model := strings.ToLower(d.ModelName)
	r := [4]int{}
	if model == "model-router" {
		r[0] = 2
	} else if strings.HasPrefix(model, "gpt-") && !strings.Contains(model, "oss") {
		r[0] = 1
	}
	if m := version.FindStringSubmatch(model); m != nil {
		r[1], _ = strconv.Atoi(m[1])
		r[2], _ = strconv.Atoi(m[2])
		if r[1] == 35 {
			r[1], r[2] = 3, 5
		}
	}
	for _, special := range []string{"nano", "mini", "-pro", "codex", "chat"} {
		if strings.Contains(model, special) {
			r[3]--
		}
	}
	return r
}

// Best returns the deployment to use when nobody has chosen one.
func (s Snapshot) Best() (Deployment, bool) {
	if len(s.Deployments) == 0 {
		return Deployment{}, false
	}
	best := s.Deployments[0]
	for _, d := range s.Deployments[1:] {
		if a, b := d.rank(), best.rank(); slices.Compare(a[:], b[:]) > 0 {
			best = d
		}
	}
	return best, true
}
