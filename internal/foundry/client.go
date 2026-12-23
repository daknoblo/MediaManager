package foundry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	apiVersion       = "2024-10-01"
	armScope         = "https://management.azure.com/.default"
	inferenceScope   = "https://cognitiveservices.azure.com/.default"
	discoveryTimeout = 45 * time.Second
	tokenTimeout     = 20 * time.Second
	maxResponseBytes = 4 << 20
	maxCatalogBytes  = 16 << 20
	maxPages         = 100
	maxDeployments   = 10000
	// accountTimeout bounds reading one account, so a slow neighbour cannot
	// consume the whole discovery window.
	accountTimeout = 25 * time.Second
	maxAccounts    = 256
	// maxParallelAccounts limits concurrent ARM reads across accounts.
	maxParallelAccounts = 4
	maxAttempts         = 3
	maxRetryDelay       = 10 * time.Second
	// tokenSkew renews a token before it expires so a long discovery run does
	// not fail on a token that lapses mid-flight.
	tokenSkew = 2 * time.Minute
)

// Client holds one service-principal identity and its token cache. Tokens are
// requested directly from the Entra token endpoint, which keeps the static
// binary free of the Azure SDK dependency tree. Do not copy a Client.
type Client struct {
	resourceID string
	identity   Identity
	httpClient *http.Client
	timeout    time.Duration
	// arm and login are the pinned service origins. Tests replace them.
	arm, login string
	// retryBase is the first retry delay for transient ARM failures.
	retryBase time.Duration

	mu sync.RWMutex
	// endpoints holds the inference endpoints verified by the last discovery,
	// one per account. The map is replaced, never modified.
	endpoints  map[string]bool
	generation uint64
	tokens     map[string]cachedToken
}

type cachedToken struct {
	value     string
	expiresAt time.Time
}

// New validates the identity and returns a discovery client.
func New(identity Identity) (*Client, error) {
	id := strings.TrimSuffix(strings.TrimSpace(identity.ResourceID), "/")
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	tenant, clientID := strings.TrimSpace(identity.TenantID), strings.TrimSpace(identity.ClientID)
	if !validUUID(tenant) || !validUUID(clientID) || strings.TrimSpace(identity.ClientSecret) == "" {
		return nil, errors.New("the identity needs an explicit tenant ID and client ID (both UUIDs) and a client secret")
	}
	return &Client{
		resourceID: id,
		identity:   Identity{ResourceID: id, TenantID: tenant, ClientID: clientID, ClientSecret: identity.ClientSecret},
		httpClient: newHTTPClient(),
		timeout:    discoveryTimeout,
		arm:        armOrigin,
		login:      loginOrigin,
		retryBase:  200 * time.Millisecond,
		tokens:     map[string]cachedToken{},
	}, nil
}

// ResourceID returns the validated account resource ID.
func (c *Client) ResourceID() string { return c.resourceID }

// TenantID returns the validated tenant ID.
func (c *Client) TenantID() string { return c.identity.TenantID }

// ClientID returns the validated application ID.
func (c *Client) ClientID() string { return c.identity.ClientID }

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second, CheckRedirect: refuseRedirect,
		Transport: &http.Transport{
			Proxy:             http.ProxyFromEnvironment,
			DialContext:       (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2: true, MaxIdleConns: 10, IdleConnTimeout: 90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 10 * time.Second,
			ExpectContinueTimeout: time.Second,
		},
	}
}

// refuseRedirect keeps the bearer token and the client secret on the origin
// they were addressed to.
func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Refresh discovers only the anchor account named by the resource ID.
func (c *Client) Refresh(ctx context.Context) (Snapshot, error) {
	return c.refresh(ctx, Snapshot{}, false)
}

// RefreshGroup discovers the anchor account and every other OpenAI or AI
// Services account of its resource group. It fails only when no usable data
// remains: a failing account falls back to its previous result, and an
// unreadable group leaves the anchor and the previous accounts in place.
func (c *Client) RefreshGroup(ctx context.Context, previous Snapshot) (Snapshot, error) {
	return c.refresh(ctx, previous, true)
}

// discoverAccount reads one account's endpoint and chat deployments from ARM.
func (c *Client) discoverAccount(ctx context.Context, id string) (Account, error) {
	budget := int64(maxCatalogBytes)
	var account struct {
		ID         string            `json:"id"`
		Location   string            `json:"location"`
		Properties accountProperties `json:"properties"`
	}
	if err := c.getJSON(ctx, c.resourceURL(id), &account, &budget); err != nil {
		return Account{}, err
	}
	if !strings.EqualFold(account.ID, id) {
		return Account{}, errors.New("the Azure response does not belong to the requested resource ID")
	}
	parts := strings.Split(id, "/")
	name := parts[len(parts)-1]
	endpoint, err := selectEndpoint(account.Properties, name)
	if err != nil {
		return Account{}, err
	}
	location := cleanLocation(account.Location)
	deployments, err := c.listDeployments(ctx, id, name, location, &budget)
	if err != nil {
		return Account{}, err
	}
	return Account{ResourceID: id, Name: name, Location: location, Endpoint: endpoint,
		Anchor: strings.EqualFold(id, c.resourceID), Deployments: deployments}, nil
}

// cleanLocation keeps a region label printable and short.
func cleanLocation(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		return ""
	}
	for _, ch := range s {
		if ch < ' ' || ch == 0x7f {
			return ""
		}
	}
	return s
}

// listDeployments walks every deployment page of the account and keeps the
// chat-capable ones.
func (c *Client) listDeployments(ctx context.Context, resourceID, account, location string, budget *int64) ([]Deployment, error) {
	deployments := make([]Deployment, 0)
	seenPages, seenNames := make(map[string]bool), make(map[string]bool)
	total := 0
	path := resourceID + "/deployments"
	next := c.resourceURL(path)
	for page := 0; next != ""; page++ {
		if page >= maxPages || seenPages[next] {
			return nil, errors.New("the Azure deployment list is too long or repeats pages")
		}
		seenPages[next] = true
		var response struct {
			Value    *[]armDeployment `json:"value"`
			NextLink string           `json:"nextLink"`
		}
		if err := c.getJSON(ctx, next, &response, budget); err != nil {
			return nil, err
		}
		if response.Value == nil {
			return nil, errors.New("the Azure response contains no deployment list")
		}
		total += len(*response.Value)
		if total > maxDeployments {
			return nil, errors.New("the Azure deployment list exceeds the supported size")
		}
		for _, raw := range *response.Value {
			nameKey := strings.ToLower(raw.Name)
			if !validSegment(raw.Name) || seenNames[nameKey] ||
				!strings.EqualFold(raw.ID, path+"/"+raw.Name) {
				return nil, errors.New("an Azure deployment has an invalid, foreign or duplicate ID")
			}
			seenNames[nameKey] = true
			d := Deployment{
				Name: raw.Name, Account: account, Location: location, ModelName: raw.Properties.Model.Name, ModelFormat: raw.Properties.Model.Format,
				ModelVersion: raw.Properties.Model.Version, ProvisioningState: raw.Properties.ProvisioningState,
				SKU: raw.SKU.Name, Capabilities: raw.Properties.Capabilities,
			}
			if d.SupportsText() {
				deployments = append(deployments, d)
			}
		}
		if response.NextLink == "" {
			break
		}
		resolved, err := c.paginationURL(next, response.NextLink, path)
		if err != nil {
			return nil, err
		}
		next = resolved
	}
	sort.Slice(deployments, func(i, j int) bool { return deployments[i].Name < deployments[j].Name })
	return deployments, nil
}

type armDeployment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	SKU  struct {
		Name string `json:"name"`
	} `json:"sku"`
	Properties struct {
		Model struct {
			Name    string `json:"name"`
			Format  string `json:"format"`
			Version string `json:"version"`
		} `json:"model"`
		ProvisioningState string            `json:"provisioningState"`
		Capabilities      map[string]string `json:"capabilities"`
	} `json:"properties"`
}

// Authorize signs a text request for one of the endpoints verified by the last
// discovery, one per account. It only ever signs a POST to exactly such an
// endpoint, so a mutated destination cannot receive the token. Callers must
// refuse redirects on their own transport; this hook does not own it.
func (c *Client) Authorize(req *http.Request) error {
	if req == nil {
		return errors.New("authorization requires an HTTP request")
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	for key := range req.Header {
		if strings.EqualFold(key, "api-key") || strings.EqualFold(key, "Authorization") {
			delete(req.Header, key)
		}
	}
	if c == nil {
		return errors.New("the Azure client is not initialised")
	}
	c.mu.RLock()
	endpoints := c.endpoints
	c.mu.RUnlock()
	target, known := "", false
	if cleanURL(req.URL) && req.URL.RawQuery == "" {
		for _, operation := range []string{"/chat/completions", "/responses"} {
			if base, ok := strings.CutSuffix(req.URL.String(), operation); ok {
				target, known = base, true
			}
		}
	}
	if !known || !endpoints[target] ||
		(req.Host != "" && req.Host != req.URL.Host) ||
		req.Method != http.MethodPost || req.RequestURI != "" {
		return errors.New("the Azure target is not verified by a successful discovery")
	}
	token, err := c.token(req.Context(), inferenceScope)
	if err != nil {
		return err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.endpoints[target] {
		return errors.New("the Azure discovery changed during authorization")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// token returns a cached access token for the scope, requesting a new one from
// the tenant's Entra token endpoint when none is valid.
func (c *Client) token(ctx context.Context, scope string) (string, error) {
	c.mu.RLock()
	cached, ok := c.tokens[scope]
	c.mu.RUnlock()
	if ok && time.Until(cached.expiresAt) > tokenSkew {
		return cached.value, nil
	}

	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", safeError(ctx, err, "Azure sign-in")
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.identity.ClientID},
		"client_secret": {c.identity.ClientSecret},
		"scope":         {scope},
	}
	target := c.login + "/" + c.identity.TenantID + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		return "", errors.New("the Azure sign-in request could not be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", safeError(ctx, err, "Azure sign-in")
	}
	body, err := readResponse(ctx, resp, maxResponseBytes)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		// The body carries the client secret's failure reason and must not be
		// reflected; the Entra error code alone identifies the problem.
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &failure)
		code := strings.TrimSpace(failure.Error)
		if !validSegment(code) {
			code = ""
		}
		return "", signInError{status: resp.StatusCode, code: code}
	}

	var parsed struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", errors.New("the Azure sign-in response is not valid JSON")
	}
	if parsed.AccessToken == "" || strings.ContainsAny(parsed.AccessToken, "\r\n") ||
		!strings.EqualFold(parsed.TokenType, "Bearer") || parsed.ExpiresIn <= 0 {
		return "", errors.New("the sign-in did not return a usable access token")
	}
	expiresAt := time.Now().Add(time.Duration(parsed.ExpiresIn) * time.Second)

	c.mu.Lock()
	if c.tokens == nil {
		c.tokens = map[string]cachedToken{}
	}
	c.tokens[scope] = cachedToken{value: parsed.AccessToken, expiresAt: expiresAt}
	c.mu.Unlock()
	return parsed.AccessToken, nil
}

// signInError is a refused sign-in. The code is the one Entra uses.
type signInError struct {
	status int
	code   string
}

func (e signInError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("Azure sign-in failed (HTTP %d, %s); check tenant, client ID, secret and permissions", e.status, e.code)
	}
	return fmt.Sprintf("Azure sign-in failed (HTTP %d); check tenant, client ID, secret and permissions", e.status)
}

// statusError is a non-200 ARM answer. Its body is never read or reflected.
type statusError struct{ status int }

func (e statusError) Error() string {
	if retryable(e.status) {
		return fmt.Sprintf("the Azure query failed (HTTP %d); Azure is busy or unavailable, try again later", e.status)
	}
	return fmt.Sprintf("the Azure query failed (HTTP %d); check the resource ID and the service principal's Reader role",
		e.status)
}

func retryable(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// retryDelay honours Retry-After and otherwise backs off exponentially. A
// server that asks for a longer pause than maxRetryDelay is not waited for.
func (c *Client) retryDelay(headers http.Header, attempt int) (time.Duration, bool) {
	delay := c.retryBase << attempt
	if raw := headers.Get("Retry-After"); raw != "" {
		seconds, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return 0, false
		}
		delay = time.Duration(seconds) * time.Second
	}
	return delay, delay <= maxRetryDelay
}

// getJSON performs one authenticated ARM read within the catalog byte budget.
// Throttling, server errors and timeouts are retried a few times; every other
// failure is final.
func (c *Client) getJSON(ctx context.Context, endpoint string, target any, budget *int64) error {
	for attempt := 0; ; attempt++ {
		body, headers, err := c.getOnce(ctx, endpoint, *budget)
		if err == nil {
			*budget -= int64(len(body))
			if err := json.Unmarshal(body, target); err != nil {
				return errors.New("the Azure response is not valid JSON")
			}
			return nil
		}
		var status statusError
		var timeout net.Error
		transient := (errors.As(err, &status) && retryable(status.status)) ||
			(ctx.Err() == nil && errors.As(err, &timeout) && timeout.Timeout())
		if !transient || attempt+1 >= maxAttempts {
			return err
		}
		delay, ok := c.retryDelay(headers, attempt)
		if deadline, has := ctx.Deadline(); has && delay >= time.Until(deadline) {
			ok = false
		}
		if !ok {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return safeError(ctx, ctx.Err(), "Azure query")
		case <-timer.C:
		}
	}
}

// getOnce performs one authenticated ARM GET.
func (c *Client) getOnce(ctx context.Context, endpoint string, budget int64) ([]byte, http.Header, error) {
	token, err := c.token(ctx, armScope)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, errors.New("the Azure query could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, timeoutAware{safeError(ctx, err, "Azure query"), err}
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, resp.Header, statusError{status: resp.StatusCode}
	}
	body, err := readResponse(ctx, resp, budget)
	return body, resp.Header, err
}

// timeoutAware keeps the sanitised message but remembers whether the cause was
// a network timeout, which getJSON retries.
type timeoutAware struct {
	error
	cause error
}

func (e timeoutAware) Unwrap() []error { return []error{e.error, e.cause} }

// readResponse consumes a bounded response body and always closes it.
func readResponse(ctx context.Context, resp *http.Response, budget int64) ([]byte, error) {
	defer func() { _ = resp.Body.Close() }()
	limit := min(int64(maxResponseBytes), budget)
	if resp.ContentLength > limit {
		return nil, errors.New("the Azure response exceeds the permitted size")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, safeError(ctx, err, "reading the Azure response")
	}
	if int64(len(body)) > limit {
		return nil, errors.New("the Azure response exceeds the permitted size")
	}
	return bytes.TrimSpace(body), nil
}

type interruptedError struct{ cause error }

func (e interruptedError) Error() string {
	if errors.Is(e.cause, context.DeadlineExceeded) {
		return "the Azure request timed out"
	}
	return "the Azure request was cancelled"
}

func (e interruptedError) Unwrap() error { return e.cause }

// safeError converts a transport failure into a message that cannot leak the
// request target or credentials into the UI.
func safeError(ctx context.Context, err error, action string) error {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(ctx.Err(), cause) || errors.Is(err, cause) {
			return interruptedError{cause: cause}
		}
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return errors.New(action + " timed out")
	}
	return errors.New(action + " failed; check the identity, its permissions and the network connection")
}
