// Package cockpitclient is the WB daemon's HTTP client for Sneat Dev Cockpit
// (spec/features/cockpit-connect). Every failure is a typed cockpit.ErrorCode; the
// text of a Cockpit response is never kept.
package cockpitclient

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

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/hubaddress"
)

// Default timeouts.
const (
	DefaultConnectTimeout = 10 * time.Second
	DefaultTotalTimeout   = 30 * time.Second
	maxCredentialBytes    = cockpit.MaxCredentialLength
)

// Error is a typed Cockpit failure.
type Error struct {
	Code cockpit.ErrorCode
	// RetryAfter is Cockpit's Retry-After for rate_limited, zero when absent.
	RetryAfter time.Duration
	// MinimumSchemaVersion is the version Cockpit requires for schema_unsupported.
	MinimumSchemaVersion int
}

func (err *Error) Error() string { return "cockpit: " + string(err.Code) }

// CodeOf is the cockpit.ErrorCode of err, or "" when err is not a Cockpit failure.
func CodeOf(err error) cockpit.ErrorCode {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Code
	}
	return ""
}

// ErrInvalidURL is returned for a Cockpit address a credential may not be sent to.
var ErrInvalidURL = errors.New("cockpit url must be https, or http on a loopback host, with no path")

// ErrCredential is returned when the credential file is missing, not private,
// or not one token.
var ErrCredential = errors.New("cockpit credential file must be one private token")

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

// Client talks to one Cockpit origin.
type Client struct {
	origin     string
	credential string
	http       *http.Client
}

// New returns a client for the Cockpit at rawURL.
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
	response cockpit.Validator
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
		code := cockpit.ErrorUnreachable
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			code = cockpit.ErrorTimeout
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
		if err := cockpit.Decode(response.Body, cockpit.MaxResponseBytes, c.response); err != nil {
			return status, &Error{Code: cockpit.ErrorRejectedPayload}
		}
		return status, nil
	}
	return response.StatusCode, statusError(response)
}

func statusError(response *http.Response) error {
	switch response.StatusCode {
	case http.StatusUnauthorized:
		// Only 401 says the credential is no longer valid
		// (cockpit-connect#req:revocation-is-respected); a 403 may come from a
		// proxy or firewall on the way, so it is retried like any outage.
		return &Error{Code: cockpit.ErrorRevoked}
	case http.StatusRequestEntityTooLarge:
		return &Error{Code: cockpit.ErrorTooLarge}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return &Error{Code: cockpit.ErrorRejectedPayload}
	case http.StatusUpgradeRequired:
		var body cockpit.SchemaUnsupported
		minimum := 0
		if cockpit.Decode(response.Body, cockpit.MaxResponseBytes, &body) == nil {
			minimum = body.MinimumSchemaVersion
		}
		return &Error{Code: cockpit.ErrorSchemaUnsupported, MinimumSchemaVersion: minimum}
	case http.StatusTooManyRequests:
		retry := time.Duration(0)
		if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 {
			retry = time.Duration(seconds) * time.Second
		}
		return &Error{Code: cockpit.ErrorRateLimited, RetryAfter: retry}
	default:
		return &Error{Code: cockpit.ErrorUnreachable}
	}
}

func encode(value cockpit.Validator) ([]byte, error) {
	if err := value.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// Start opens a device grant (unauthenticated).
func (client *Client) Start(ctx context.Context, request cockpit.ConnectStartRequest) (cockpit.ConnectStartResponse, error) {
	var response cockpit.ConnectStartResponse
	body, err := encode(request)
	if err != nil {
		return response, err
	}
	_, err = client.do(ctx, call{method: http.MethodPost, path: cockpit.PathConnectStart, body: body,
		accept: []int{http.StatusOK}, response: &response})
	return response, err
}

// Token polls a device grant (unauthenticated). A grant error is a normal
// answer: it comes back in the response, not as an error.
func (client *Client) Token(ctx context.Context, deviceCode string) (cockpit.ConnectTokenResponse, error) {
	var response cockpit.ConnectTokenResponse
	body, err := encode(cockpit.ConnectTokenRequest{DeviceCode: deviceCode})
	if err != nil {
		return response, err
	}
	status, err := client.do(ctx, call{method: http.MethodPost, path: cockpit.PathConnectToken, body: body,
		accept: []int{http.StatusOK, http.StatusBadRequest}, response: &response})
	if err == nil && (status == http.StatusOK) != (response.Error == "") {
		return cockpit.ConnectTokenResponse{}, &Error{Code: cockpit.ErrorRejectedPayload}
	}
	return response, err
}

// Self reads Cockpit's record of this machine.
func (client *Client) Self(ctx context.Context) (cockpit.MachineSelf, error) {
	var response cockpit.MachineSelf
	_, err := client.do(ctx, call{method: http.MethodGet, path: cockpit.PathMachineSelf, auth: true,
		accept: []int{http.StatusOK}, response: &response})
	return response, err
}

// Revoke deletes this machine's credential at Cockpit. A 404 means Cockpit no
// longer has the machine, which is what revoking asks for.
func (client *Client) Revoke(ctx context.Context) error {
	_, err := client.do(ctx, call{method: http.MethodDelete, path: cockpit.PathMachineSelf, auth: true,
		accept: []int{http.StatusNoContent, http.StatusOK, http.StatusNotFound}})
	return err
}

// Publish sends a snapshot gzip-encoded, refusing locally one over the bounds
// (cockpit-connect#req:bounded-payload).
func (client *Client) Publish(ctx context.Context, request cockpit.SnapshotRequest) (cockpit.SnapshotReceipt, error) {
	var receipt cockpit.SnapshotReceipt
	body, err := encode(request)
	if err != nil {
		return receipt, err
	}
	if len(body) > cockpit.MaxDecodedSnapshotBytes {
		return receipt, &Error{Code: cockpit.ErrorTooLarge}
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = writer.Write(body)
	_ = writer.Close()
	if compressed.Len() > cockpit.MaxCompressedSnapshotBytes {
		return receipt, &Error{Code: cockpit.ErrorTooLarge}
	}
	_, err = client.do(ctx, call{method: http.MethodPut, path: cockpit.PathSnapshot, body: compressed.Bytes(), gzipped: true,
		auth: true, accept: []int{http.StatusOK}, response: &receipt})
	if err == nil && receipt.Hash != request.Hash {
		return cockpit.SnapshotReceipt{}, &Error{Code: cockpit.ErrorRejectedPayload}
	}
	return receipt, err
}

// Heartbeat sends the periodic liveness signal.
func (client *Client) Heartbeat(ctx context.Context, request cockpit.HeartbeatRequest) error {
	body, err := encode(request)
	if err != nil {
		return err
	}
	_, err = client.do(ctx, call{method: http.MethodPost, path: cockpit.PathHeartbeat, body: body, auth: true,
		accept: []int{http.StatusNoContent, http.StatusOK}})
	return err
}
