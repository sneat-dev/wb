// Package consoleclient is the WB daemon's HTTP client for Sneat Dev Console
// (spec/features/console-connect). Every failure is a typed console.ErrorCode; the
// text of a Console response is never kept.
package consoleclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/api/console"
	"github.com/sneat-dev/wb/internal/hubaddress"
)

// Default timeouts.
const (
	DefaultConnectTimeout = 10 * time.Second
	DefaultTotalTimeout   = 30 * time.Second
	maxCredentialBytes    = console.MaxCredentialLength
)

// Error is a typed Console failure.
type Error struct {
	Code console.ErrorCode
	// RetryAfter is Console's Retry-After for rate_limited, zero when absent.
	RetryAfter time.Duration
	// MinimumSchemaVersion is the version Console requires for schema_unsupported.
	MinimumSchemaVersion int
}

func (err *Error) Error() string { return "console: " + string(err.Code) }

// CodeOf is the console.ErrorCode of err, or "" when err is not a Console failure.
func CodeOf(err error) console.ErrorCode {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Code
	}
	return ""
}

// ErrInvalidURL is returned for a Console address a credential may not be sent to.
var ErrInvalidURL = errors.New("console url must be https, or http on a loopback host, with no path")

// ErrCredential is returned when the credential file is missing, not private,
// or not one token.
var ErrCredential = errors.New("console credential file must be one private token")

// Options configures a Client.
type Options struct {
	// CredentialFile holds the machine credential; empty for the unauthenticated
	// connect routes only.
	CredentialFile string
	Connect        time.Duration
	Total          time.Duration
	// Transport replaces the default transport (tests).
	Transport http.RoundTripper
}

// Client talks to one Console origin.
type Client struct {
	origin     string
	credential string
	http       *http.Client
}

// New returns a client for the Console at rawURL.
func New(rawURL string, options Options) (*Client, error) {
	if !hubaddress.Valid(rawURL) {
		return nil, ErrInvalidURL
	}
	connect, total := options.Connect, options.Total
	if connect <= 0 {
		connect = DefaultConnectTimeout
	}
	if total <= 0 {
		total = DefaultTotalTimeout
	}
	transport := options.Transport
	if transport == nil {
		transport = &http.Transport{
			Proxy:                  hubaddress.Proxy,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			DialContext:            (&net.Dialer{Timeout: connect}).DialContext,
			TLSHandshakeTimeout:    connect,
			ResponseHeaderTimeout:  total,
			MaxResponseHeaderBytes: 64 << 10,
			MaxIdleConnsPerHost:    1,
			IdleConnTimeout:        90 * time.Second,
			ForceAttemptHTTP2:      true,
		}
	}
	return &Client{origin: hubaddress.Origin(rawURL), credential: options.CredentialFile, http: &http.Client{
		Timeout:   total,
		Transport: transport,
		// A redirect is never followed, so the bearer reaches the configured host only.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func readCredential(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", ErrCredential
	}
	raw, err := os.ReadFile(path)
	token := strings.TrimSpace(string(raw))
	if err != nil || token == "" || len(token) > maxCredentialBytes || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", ErrCredential
	}
	return token, nil
}

type call struct {
	method   string
	path     string
	body     []byte
	gzipped  bool
	auth     bool
	accept   []int
	response console.Validator
}

func (client *Client) do(ctx context.Context, c call) (int, error) {
	var reader io.Reader
	if c.body != nil {
		reader = bytes.NewReader(c.body)
	}
	request, err := http.NewRequestWithContext(ctx, c.method, client.origin+c.path, reader)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Accept", "application/json")
	if c.body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.gzipped {
		request.Header.Set("Content-Encoding", "gzip")
	}
	if c.auth {
		token, err := readCredential(client.credential)
		if err != nil {
			return 0, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.http.Do(request)
	if err != nil {
		code := console.ErrorUnreachable
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			code = console.ErrorTimeout
		}
		return 0, &Error{Code: code}
	}
	defer func() { _ = response.Body.Close() }()
	for _, status := range c.accept {
		if response.StatusCode != status {
			continue
		}
		if c.response == nil {
			return status, nil
		}
		if err := console.Decode(response.Body, console.MaxResponseBytes, c.response); err != nil {
			return status, &Error{Code: console.ErrorRejectedPayload}
		}
		return status, nil
	}
	return response.StatusCode, statusError(response)
}

func statusError(response *http.Response) error {
	switch response.StatusCode {
	case http.StatusUnauthorized:
		// Only 401 says the credential is no longer valid
		// (console-connect#req:revocation-is-respected); a 403 may come from a
		// proxy or firewall on the way, so it is retried like any outage.
		return &Error{Code: console.ErrorRevoked}
	case http.StatusRequestEntityTooLarge:
		return &Error{Code: console.ErrorTooLarge}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return &Error{Code: console.ErrorRejectedPayload}
	case http.StatusUpgradeRequired:
		var body console.SchemaUnsupported
		minimum := 0
		if console.Decode(response.Body, console.MaxResponseBytes, &body) == nil {
			minimum = body.MinimumSchemaVersion
		}
		return &Error{Code: console.ErrorSchemaUnsupported, MinimumSchemaVersion: minimum}
	case http.StatusTooManyRequests:
		retry := time.Duration(0)
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 {
			retry = time.Duration(seconds) * time.Second
		}
		return &Error{Code: console.ErrorRateLimited, RetryAfter: retry}
	default:
		return &Error{Code: console.ErrorUnreachable}
	}
}

func encode(value console.Validator) ([]byte, error) {
	if err := value.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// Start opens a device grant (unauthenticated).
func (client *Client) Start(ctx context.Context, request console.ConnectStartRequest) (console.ConnectStartResponse, error) {
	var response console.ConnectStartResponse
	body, err := encode(request)
	if err != nil {
		return response, err
	}
	_, err = client.do(ctx, call{method: http.MethodPost, path: console.PathConnectStart, body: body,
		accept: []int{http.StatusOK}, response: &response})
	return response, err
}

// Token polls a device grant (unauthenticated). A grant error is a normal
// answer: it comes back in the response, not as an error.
func (client *Client) Token(ctx context.Context, deviceCode string) (console.ConnectTokenResponse, error) {
	var response console.ConnectTokenResponse
	body, err := encode(console.ConnectTokenRequest{DeviceCode: deviceCode})
	if err != nil {
		return response, err
	}
	status, err := client.do(ctx, call{method: http.MethodPost, path: console.PathConnectToken, body: body,
		accept: []int{http.StatusOK, http.StatusBadRequest}, response: &response})
	if err == nil && (status == http.StatusOK) != (response.Error == "") {
		return console.ConnectTokenResponse{}, &Error{Code: console.ErrorRejectedPayload}
	}
	return response, err
}

// Self reads Console's record of this machine.
func (client *Client) Self(ctx context.Context) (console.MachineSelf, error) {
	var response console.MachineSelf
	_, err := client.do(ctx, call{method: http.MethodGet, path: console.PathMachineSelf, auth: true,
		accept: []int{http.StatusOK}, response: &response})
	return response, err
}

// Revoke deletes this machine's credential at Console. A 404 means Console no
// longer has the machine, which is what revoking asks for.
func (client *Client) Revoke(ctx context.Context) error {
	_, err := client.do(ctx, call{method: http.MethodDelete, path: console.PathMachineSelf, auth: true,
		accept: []int{http.StatusNoContent, http.StatusOK, http.StatusNotFound}})
	return err
}

// Publish sends a snapshot gzip-encoded, refusing locally one over the bounds
// (console-connect#req:bounded-payload).
func (client *Client) Publish(ctx context.Context, request console.SnapshotRequest) (console.SnapshotReceipt, error) {
	var receipt console.SnapshotReceipt
	body, err := encode(request)
	if err != nil {
		return receipt, err
	}
	if len(body) > console.MaxDecodedSnapshotBytes {
		return receipt, &Error{Code: console.ErrorTooLarge}
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = writer.Write(body)
	_ = writer.Close()
	if compressed.Len() > console.MaxCompressedSnapshotBytes {
		return receipt, &Error{Code: console.ErrorTooLarge}
	}
	_, err = client.do(ctx, call{method: http.MethodPut, path: console.PathSnapshot, body: compressed.Bytes(), gzipped: true,
		auth: true, accept: []int{http.StatusOK}, response: &receipt})
	if err == nil && receipt.Hash != request.Hash {
		return console.SnapshotReceipt{}, &Error{Code: console.ErrorRejectedPayload}
	}
	return receipt, err
}

// Heartbeat sends the periodic liveness signal.
func (client *Client) Heartbeat(ctx context.Context, request console.HeartbeatRequest) error {
	body, err := encode(request)
	if err != nil {
		return err
	}
	_, err = client.do(ctx, call{method: http.MethodPost, path: console.PathHeartbeat, body: body, auth: true,
		accept: []int{http.StatusNoContent, http.StatusOK}})
	return err
}
