// Package messageboardclient calls the isolated Cockpit decision API over
// literal-loopback HTTP. The caller must corroborate the registered WB session
// against the owner-only fixture configuration before passing credential data.
package messageboardclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sneat-dev/wb/internal/messageboard"
)

const (
	MaxWait          = 25 * time.Second
	maxResponseBytes = 4 << 20
)

var (
	ErrUsage       = messageboard.ErrUsage
	ErrUnavailable = messageboard.ErrUnavailable
	ErrDenied      = messageboard.ErrDenied
	ErrConflict    = messageboard.ErrConflict
	ErrResync      = messageboard.ErrResync
	ErrCapacity    = messageboard.ErrCapacity
	ErrTimeout     = errors.New("shared messageboard wait timed out")
	ErrCancelled   = errors.New("shared messageboard wait cancelled")
)

type Config struct {
	BaseURL, SpaceID, SessionID, Token string
}

type Client struct {
	base                  url.URL
	space, session, token string
	http                  *http.Client
}

type Request struct {
	Operation, ID, Page, Session string
	Timeout                      time.Duration
	Mutation                     Mutation
}

type Mutation struct {
	Key         string   `json:"key"`
	Body        string   `json:"body,omitempty"`
	Assignee    string   `json:"assignee,omitempty"`
	Blocking    bool     `json:"blocking,omitempty"`
	Choices     []string `json:"choices,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	Entry       string   `json:"entry,omitempty"`
	Worktree    string   `json:"worktree,omitempty"`
	Repo        string   `json:"repo,omitempty"`
	Task        string   `json:"task,omitempty"`
	Effort      string   `json:"effort,omitempty"`
}

type Result struct {
	Status     string
	HTTPStatus int
	Body       json.RawMessage
	Key        string
}

// New accepts only the literal loopback origin of an isolated fixture.
// The bearer credential is issued to the exact registered session by the fixture.
func New(config Config) (*Client, error) {
	if !safeSegment(config.SpaceID) || !safeSegment(config.SessionID) ||
		!strings.HasPrefix(config.SessionID, "wbs-") || len(config.SessionID) <= len("wbs-") ||
		!validCredential(config.Token) {
		return nil, ErrUsage
	}
	base, err := loopbackOrigin(config.BaseURL)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 28 * time.Second,
	}
	return &Client{
		base: base, space: config.SpaceID, session: config.SessionID, token: config.Token,
		http: &http.Client{Transport: transport, Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func loopbackOrigin(raw string) (url.URL, error) {
	base, err := url.Parse(raw)
	if err != nil || base.Scheme != "http" || base.User != nil || base.Path != "" ||
		base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || strings.Contains(raw, "#") {
		return url.URL{}, ErrUsage
	}
	host, port := base.Hostname(), base.Port()
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 ||
		host != "127.0.0.1" && host != "::1" || base.Host != net.JoinHostPort(host, port) {
		return url.URL{}, ErrUsage
	}
	return *base, nil
}

func validCredential(s string) bool {
	return s != "" && len(s) <= 4096 && strings.IndexFunc(s, func(r rune) bool { return r <= 32 || r >= 127 }) == -1
}

func safeSegment(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.IndexFunc(s, func(r rune) bool { return !safeRune(r) }) == -1
}

func safeRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
}

type endpoint struct {
	readOnly, thread, paged, requiresBody bool
}

var endpoints = map[string]endpoint{
	"ask":     {requiresBody: true},
	"pending": {readOnly: true, paged: true},
	"history": {readOnly: true, paged: true},
	"inbox":   {readOnly: true, paged: true},
	"thread":  {readOnly: true, thread: true, paged: true},
	"wait":    {readOnly: true, thread: true},
	"reply":   {thread: true, requiresBody: true},
	"answer":  {thread: true, requiresBody: true},
	"cancel":  {thread: true},
	"read":    {thread: true},
	"ack":     {thread: true},
}

func (c *Client) Do(ctx context.Context, req Request) (Result, error) {
	route, exists := endpoints[req.Operation]
	if !exists {
		return Result{}, ErrUsage
	}
	target, err := c.target(req, route)
	if err != nil {
		return Result{}, err
	}
	result := Result{}
	method := http.MethodGet
	var body []byte
	if !route.readOnly {
		method = http.MethodPost
		if req.Mutation.Key == "" && (req.Operation == "read" || req.Operation == "ack") {
			if req.Mutation.Entry == "" {
				req.Mutation.Entry = req.ID
			}
			data := fmt.Sprintf("%q %q %q %q %q", c.space, c.session, req.Operation, req.ID, req.Mutation.Entry)
			req.Mutation.Key = "effect_" + fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
		}
		result.Key = req.Mutation.Key
		body, err = encodeMutation(req, route)
		if err != nil {
			return result, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return result, ErrUsage
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("X-WB-Session-ID", c.session)
	if !route.readOnly {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return result, errors.Join(ErrCancelled, ctx.Err())
		}
		return result, ErrUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	return decodeResponse(response, req, result)
}

func (c *Client) target(req Request, route endpoint) (string, error) {
	if route.thread && !safeSegment(req.ID) || !route.thread && req.ID != "" ||
		len(req.Page) > 1024 || req.Page != "" && (!route.paged || strings.IndexFunc(req.Page, func(r rune) bool { return !safeRune(r) }) != -1) ||
		req.Session != "" && (req.Operation != "history" || len(req.Session) > 128 || strings.IndexFunc(req.Session, func(r rune) bool { return !safeRune(r) }) != -1) ||
		req.Timeout != 0 && req.Operation != "wait" ||
		req.Timeout < 0 || req.Timeout > MaxWait || req.Timeout%time.Second != 0 {
		return "", ErrUsage
	}
	target := c.base
	target.Path = "/v0/cockpit/messageboard/" + c.space
	query := make(url.Values)
	if route.thread {
		target.Path += "/threads/" + req.ID
		if req.Operation != "thread" {
			target.Path += "/" + req.Operation
		}
	} else {
		target.Path += "/" + req.Operation
	}
	if req.Page != "" {
		query.Set("page", req.Page)
	}
	if req.Session != "" {
		query.Set("session", req.Session)
	}
	if req.Operation == "wait" {
		query.Set("timeout", strconv.FormatInt(int64(req.Timeout/time.Second), 10))
	}
	target.RawQuery = query.Encode()
	return target.String(), nil
}

func encodeMutation(req Request, route endpoint) ([]byte, error) {
	m := req.Mutation
	if len(m.Key) == 0 || len(m.Key) > 128 || strings.IndexFunc(m.Key, func(r rune) bool { return !safeRune(r) }) != -1 ||
		len(m.Body) > messageboard.MaxBody || !utf8.ValidString(m.Body) ||
		route.requiresBody && strings.TrimSpace(m.Body) == "" || !route.requiresBody && m.Body != "" ||
		m.Entry != "" && (!safeSegment(m.Entry) || req.Operation != "read" && req.Operation != "ack") {
		return nil, ErrUsage
	}
	if req.Operation != "ask" && (m.Assignee != "" || m.Blocking || len(m.Choices) != 0 || m.Recommended != "" ||
		m.Worktree != "" || m.Repo != "" || m.Task != "" || m.Effort != "") {
		return nil, ErrUsage
	}
	// Mutation contains only JSON primitives and strings. The encoded ceiling
	// also bounds option, context and future request fields.
	payload, _ := json.Marshal(m)
	if len(payload) > 96<<10 {
		return nil, ErrUsage
	}
	return payload, nil
}

func decodeResponse(response *http.Response, req Request, result Result) (Result, error) {
	result.HTTPStatus = response.StatusCode
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return result, ErrUnavailable
	}
	var payload *decisionEnvelope
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return result, ErrUnavailable
	}
	switch response.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if !payload.valid(req) {
			return result, ErrUnavailable
		}
		result.Body = body
	case http.StatusBadRequest:
		result.Status = "invalid"
		return result, ErrUsage
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		result.Status = "denied"
		return result, ErrDenied
	case http.StatusConflict:
		result.Body, result.Status = body, "conflict"
		if payload.Error == "stale" {
			result.Status = "resync"
			return result, ErrResync
		}
		return result, ErrConflict
	case http.StatusTooManyRequests:
		if payload.Error == "capacity" {
			result.Status = "capacity"
			return result, ErrCapacity
		}
		result.Status = "unavailable"
		return result, ErrUnavailable
	default:
		result.Status = "unavailable"
		return result, ErrUnavailable
	}
	result.Status = payload.Status
	if req.Operation != "wait" {
		if result.Status == "" {
			result.Status = "ok"
		}
		return result, nil
	}
	switch result.Status {
	case "cancelled":
		return result, ErrCancelled
	case "timeout":
		return result, ErrTimeout
	default:
		return result, nil
	}
}

type decisionEnvelope struct {
	Status   string
	Error    string
	Question *struct{ ID, State, Terminal, Answer string }
	Receipt  *struct{ ID string }
	Counts   *struct{ Open, Blocking int }
}

func (p decisionEnvelope) valid(req Request) bool {
	if p.Error != "" {
		return false
	}
	q := p.Question
	matches := q != nil && safeSegment(q.ID) && q.ID == req.ID
	switch req.Operation {
	case "history", "inbox":
		// Cockpit omits empty collections.
		return true
	case "pending":
		return p.Counts != nil
	case "thread":
		return matches
	case "wait":
		return matches && ((p.Status == "answered" && q.State == "answered" && strings.TrimSpace(q.Answer) != "") ||
			(p.Status == "cancelled" && q.State == "cancelled") || (p.Status == "timeout" && q.State == "pending"))
	}
	if p.Receipt == nil || !safeSegment(p.Receipt.ID) {
		return false
	}
	id := p.Receipt.ID
	switch req.Operation {
	case "ask":
		return q != nil && q.ID == id && (q.State == "pending" || q.State == "answered" || q.State == "cancelled")
	case "answer":
		return matches && q.State == "answered" && q.Terminal == id && strings.TrimSpace(q.Answer) != ""
	case "cancel":
		return matches && q.State == "cancelled" && q.Terminal == id
	case "read", "ack":
		entry := req.Mutation.Entry
		if entry == "" {
			entry = req.ID
		}
		return matches && id == entry
	default:
		return matches
	}
}
