// Package agentbox is a thin Go client for the GMI AgentBox API.
//
// Public types are Agent (a registered template) and Sandbox (a launched
// container). Registering an Agent does not start anything.
package agentbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the production AgentBox API root. Resource paths such as
// /deployments and /tasks are joined onto this URL.
const DefaultBaseURL = "https://api.gmi-serving.com/v1/agents"

// DefaultWaitTimeout is the default timeout for Sandbox.WaitUntilRunning and Snapshot.WaitUntilReady.
const DefaultWaitTimeout = 300 * time.Second

// Version is the SDK version.
const Version = "0.1.0"

const (
	runningStatus = "running"
)

var waitFailureStatuses = map[string]bool{
	"error":    true,
	"deleted":  true,
	"stopped":  true,
	"stopping": true,
}

// Client is the AgentBox API client.
type Client struct {
	APIKey  string
	BaseURL string

	serviceURL string
	timeout    time.Duration

	httpClient      *http.Client
	transport       Transport
	streamTransport StreamTransport
	shellDialer     ShellDialer
	sleep           func(time.Duration)

	Agents    *AgentCollection
	Sandboxes *SandboxCollection
	Idcs      *IdcCollection
	Products  *ProductCollection
	Snapshots *SnapshotCollection
}

// Option configures a Client.
type Option func(*Client)

// WithAPIKey sets the API key explicitly, overriding GMI_AGENTBOX_API_KEY.
func WithAPIKey(apiKey string) Option {
	return func(c *Client) { c.APIKey = apiKey }
}

// WithBaseURL sets the API root explicitly, overriding GMI_AGENTBOX_BASE_URL.
// The value includes the API prefix. Production is DefaultBaseURL. The TOT
// integration root is https://ce-tot.gmicloud-dev.com/api/v1/ie/container.
func WithBaseURL(baseURL string) Option {
	return func(c *Client) { c.BaseURL = baseURL }
}

// WithTimeout sets the per-request HTTP timeout. Default is 30s.
func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.timeout = timeout }
}

// WithHTTPClient overrides the *http.Client used by the default transport.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.httpClient = httpClient }
}

// WithTransport overrides the request/response transport (for testing).
func WithTransport(transport Transport) Option {
	return func(c *Client) { c.transport = transport }
}

// WithStreamTransport overrides the streaming transport (for testing).
func WithStreamTransport(transport StreamTransport) Option {
	return func(c *Client) { c.streamTransport = transport }
}

// Beta: WithShellDialer overrides the WebSocket shell dialer (for testing).
// The shell API may change in a later release.
func WithShellDialer(dialer ShellDialer) Option {
	return func(c *Client) { c.shellDialer = dialer }
}

// WithSleep replaces the delay between polls in WaitUntilRunning and
// WaitUntilReady for testing. The hook runs synchronously and should not block.
func WithSleep(sleep func(time.Duration)) Option {
	return func(c *Client) { c.sleep = sleep }
}

func defaultAPIKey() string { return os.Getenv("GMI_AGENTBOX_API_KEY") }

func defaultBaseURL() string {
	if v := os.Getenv("GMI_AGENTBOX_BASE_URL"); v != "" {
		return v
	}
	return DefaultBaseURL
}

// validHeaderValue reports whether v is usable as an HTTP header field value:
// no control bytes other than tab, and no DEL.
func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		if b := v[i]; (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

// NewClient constructs an AgentBox client. The API key defaults to
// GMI_AGENTBOX_API_KEY and is required (via option or env var). The API root
// defaults to GMI_AGENTBOX_BASE_URL or DefaultBaseURL.
func NewClient(opts ...Option) (*Client, error) {
	c := &Client{
		APIKey:  defaultAPIKey(),
		BaseURL: defaultBaseURL(),
		timeout: 30 * time.Second,
	}
	for _, opt := range opts {
		opt(c)
	}

	c.APIKey = strings.TrimSpace(c.APIKey)
	if c.APIKey == "" {
		return nil, fmt.Errorf("agentbox: GMI_AGENTBOX_API_KEY is required (or use WithAPIKey)")
	}
	if !validHeaderValue(c.APIKey) {
		return nil, fmt.Errorf("agentbox: API key contains invalid characters")
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	c.serviceURL = c.BaseURL

	if c.httpClient == nil {
		c.httpClient = &http.Client{Timeout: c.timeout, CheckRedirect: checkRedirect}
	} else {
		c.httpClient = withRedirectPolicy(c.httpClient)
	}
	if c.transport == nil {
		c.transport = defaultTransport(c.httpClient)
	}
	if c.streamTransport == nil {
		// The stream client never carries the request Timeout (it would cut
		// long-lived streams), and has never been derived from WithHTTPClient.
		c.streamTransport = defaultStreamTransport(&http.Client{CheckRedirect: checkRedirect})
	}
	if c.shellDialer == nil {
		c.shellDialer = defaultShellDialer
	}

	c.Agents = &AgentCollection{client: c}
	c.Sandboxes = &SandboxCollection{client: c}
	c.Idcs = &IdcCollection{client: c}
	c.Products = &ProductCollection{client: c}
	c.Snapshots = &SnapshotCollection{client: c}

	return c, nil
}

func joinURL(baseURL, path string) string {
	return strings.TrimRight(baseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

func queryURL(rawURL string, params map[string]any) string {
	values := url.Values{}
	for key, value := range params {
		if value == nil {
			continue
		}
		switch v := value.(type) {
		case string:
			if v == "" {
				continue
			}
			values.Add(key, v)
		case []string:
			for _, item := range v {
				values.Add(key, item)
			}
		case int:
			values.Add(key, strconv.Itoa(v))
		case bool:
			values.Add(key, strconv.FormatBool(v))
		default:
			values.Add(key, fmt.Sprintf("%v", v))
		}
	}
	if len(values) == 0 {
		return rawURL
	}
	return rawURL + "?" + values.Encode()
}

func jsonLoads(body []byte) any {
	if len(body) == 0 {
		return nil
	}
	var parsed any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	return parsed
}

// request performs an authenticated JSON round trip and decodes the response
// body into result (if non-nil).
func (c *Client) request(ctx context.Context, method, path string, params map[string]any, body any, headers http.Header, result any) error {
	resp, err := c.requestRaw(ctx, method, path, params, body, headers)
	if err != nil {
		return err
	}
	if result == nil || len(resp.Body) == 0 {
		return nil
	}
	return json.Unmarshal(resp.Body, result)
}

func (c *Client) requestRaw(ctx context.Context, method, path string, params map[string]any, body any, extraHeaders http.Header) (*RawResponse, error) {
	fullURL := joinURL(c.serviceURL, path)

	requestHeaders := c.authHeaders(nil)
	requestHeaders.Set("Accept", "application/json")

	if len(params) > 0 {
		fullURL = queryURL(fullURL, params)
	}

	var encodedBody []byte
	switch v := body.(type) {
	case nil:
		encodedBody = nil
	case []byte:
		encodedBody = v
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("agentbox: encode request body: %w", err)
		}
		encodedBody = encoded
		if requestHeaders.Get("Content-Type") == "" {
			requestHeaders.Set("Content-Type", "application/json")
		}
	}
	for key, values := range extraHeaders {
		for _, value := range values {
			requestHeaders.Set(key, value)
		}
	}

	resp, err := c.transport(ctx, method, fullURL, requestHeaders, encodedBody)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, errorFromBody(resp.StatusCode, resp.Body)
	}
	return resp, nil
}

func (c *Client) authHeaders(extra http.Header) http.Header {
	headers := http.Header{}
	headers.Set("Accept", "application/json")
	if c.APIKey != "" {
		headers.Set("Authorization", "Bearer "+c.APIKey)
	}
	for key, values := range extra {
		for _, value := range values {
			headers.Set(key, value)
		}
	}
	return headers
}

func (c *Client) stream(ctx context.Context, path string) (*Stream, error) {
	fullURL := joinURL(c.serviceURL, path)
	headers := c.authHeaders(nil)
	headers.Set("Accept", "text/event-stream")

	raw, err := c.streamTransport(ctx, "GET", fullURL, headers, nil)
	if err != nil {
		return nil, err
	}
	if raw.StatusCode >= 300 {
		defer func() {
			_ = raw.Close()
		}()
		// Keep line breaks. If scanning fails (e.g. a line over the scanner
		// limit) the APIError is still built from what was read, so the status
		// is never lost.
		var lines []string
		for raw.Lines.Scan() {
			lines = append(lines, raw.Lines.Text())
		}
		body := []byte(strings.Join(lines, "\n"))
		return nil, errorFromBody(raw.StatusCode, body)
	}
	return &Stream{raw: raw}, nil
}

// waitUntil applies one deadline to both the refresh requests and the delays
// between them. Only the SDK's own timeout becomes a resource-specific error.
func (c *Client) waitUntil(ctx context.Context, timeout, interval time.Duration,
	poll func(context.Context) (bool, error), timeoutError func(time.Duration) error,
) error {
	if timeout == 0 {
		timeout = DefaultWaitTimeout
	}
	if interval == 0 {
		interval = 2 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := waitCtx.Deadline()

	for waitCtx.Err() == nil {
		ready, err := poll(waitCtx)
		if waitCtx.Err() != nil {
			break
		}
		if ready || err != nil {
			return err
		}

		remaining := time.Until(deadline)
		switch {
		case c.sleep != nil:
			c.sleep(min(interval, remaining))
		case interval >= remaining:
			<-waitCtx.Done()
		default:
			select {
			case <-waitCtx.Done():
			case <-time.After(interval):
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return timeoutError(timeout)
}

// Health returns local client configuration.
func (c *Client) Health() map[string]any {
	return map[string]any{
		"status":        "ok",
		"baseUrl":       c.BaseURL,
		"authenticated": c.APIKey != "",
	}
}

// Eligibility describes the organization's available runtimes and data
// centers, from GET /eligibility.
type Eligibility struct {
	Eligible    bool
	DataCenters []string
	Data        map[string]any
}

// Eligibility returns the organization's container-launch entitlement.
func (c *Client) Eligibility(ctx context.Context) (*Eligibility, error) {
	var payload map[string]any
	if err := c.request(ctx, http.MethodGet, "/eligibility", nil, nil, nil, &payload); err != nil {
		return nil, err
	}

	eligible, _ := payload["eligible"].(bool)
	var dataCenters []string
	if v, ok := payload["dataCenters"].([]any); ok {
		dataCenters = toStringSlice(v)
	} else if v, ok := payload["data_centers"].([]any); ok {
		dataCenters = toStringSlice(v)
	}

	return &Eligibility{
		Eligible:    eligible,
		DataCenters: dataCenters,
		Data:        payload,
	}, nil
}

func toStringSlice(values []any) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func compact(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for key, value := range values {
		if value == nil {
			continue
		}
		out[key] = value
	}
	return out
}
