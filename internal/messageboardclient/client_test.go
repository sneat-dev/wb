package messageboardclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func fixtureConfig() Config {
	return Config{BaseURL: "http://127.0.0.1:8081", SpaceID: "space-1", SessionID: "wbs-session", Token: "isolated-fixture-token"}
}

func testClient(t *testing.T, run roundTripFunc) *Client {
	t.Helper()
	c, err := New(fixtureConfig())
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = run
	return c
}

func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestClientRefusesNonLiteralOrAmbiguousOriginsAndIncompleteConfiguration(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"https://127.0.0.1:8081", "http://localhost:8081", "http://127.0.0.2:8081",
		"http://127.0.0.1:0", "http://127.0.0.1", "http://127.0.0.1:65536", "http://[fe80::1%25lo0]:1234",
		"http://example.org:8081", "http://127.0.0.1:8081/", "http://127.0.0.1:8081?",
		"http://127.0.0.1:8081#", "http://token@127.0.0.1:8081", "http://127.0.0.1:%zz",
	} {
		config := fixtureConfig()
		config.BaseURL = raw
		if c, err := New(config); c != nil || !errors.Is(err, ErrUsage) {
			t.Errorf("origin %q returned %v, %v", raw, c, err)
		}
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.SpaceID = ".." },
		func(c *Config) { c.SpaceID = "s/a" },
		func(c *Config) { c.SessionID = "some-human" },
		func(c *Config) { c.SessionID = "wbs-" },
		func(c *Config) { c.Token = "unsafe token" },
		func(c *Config) { c.Token = strings.Repeat("x", 4097) },
	} {
		config := fixtureConfig()
		mutate(&config)
		if c, err := New(config); c != nil || !errors.Is(err, ErrUsage) {
			t.Errorf("ambiguous fixture was accepted")
		}
	}
	config := fixtureConfig()
	config.BaseURL = "http://[::1]:8081"
	c, err := New(config)
	if err != nil || c.base.Host != "[::1]:8081" {
		t.Fatalf("valid IPv6 fixture refused: %v", err)
	}
}

func TestCommandsMatchCockpitDecisionProtocolAndRetainSessionBoundCredential(t *testing.T) {
	t.Parallel()
	tests := []struct {
		op, id, page, session           string
		timeout                         time.Duration
		mutation                        Mutation
		wantPath, wantQuery, wantMethod string
	}{
		{op: "ask", mutation: Mutation{Key: "ask-key", Body: "Question", Assignee: "responder", Choices: []string{"yes", "no"}, Recommended: "yes", Blocking: true, Task: "task-1"}, wantPath: "/ask", wantMethod: "POST"},
		{op: "pending", page: "opaque_counter", wantPath: "/pending", wantQuery: "page=opaque_counter", wantMethod: "GET"},
		{op: "history", page: "p", session: "wbs-actor", wantPath: "/history", wantQuery: "page=p&session=wbs-actor", wantMethod: "GET"},
		{op: "inbox", page: "p", wantPath: "/inbox", wantQuery: "page=p", wantMethod: "GET"},
		{op: "thread", id: "q-id", page: "p", wantPath: "/threads/q-id", wantQuery: "page=p", wantMethod: "GET"},
		{op: "reply", id: "q-id", mutation: Mutation{Body: "clarification", Key: "exact_key"}, wantPath: "/threads/q-id/reply", wantMethod: "POST"},
		{op: "answer", id: "q-id", mutation: Mutation{Body: "yes", Key: "exact_key"}, wantPath: "/threads/q-id/answer", wantMethod: "POST"},
		{op: "cancel", id: "q-id", mutation: Mutation{Key: "cancel-key"}, wantPath: "/threads/q-id/cancel", wantMethod: "POST"},
		{op: "read", id: "q-id", mutation: Mutation{Entry: "reply-1"}, wantPath: "/threads/q-id/read", wantMethod: "POST"},
		{op: "ack", id: "q-id", wantPath: "/threads/q-id/ack", wantMethod: "POST"},
		{op: "wait", id: "q-id", timeout: 25 * time.Second, wantPath: "/threads/q-id/wait", wantQuery: "timeout=25", wantMethod: "GET"},
	}
	for _, tc := range tests {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			var submitted Mutation
			c := testClient(t, func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "127.0.0.1:8081" || req.URL.Path != "/v0/cockpit/messageboard/space-1"+tc.wantPath ||
					req.URL.RawQuery != tc.wantQuery || req.Method != tc.wantMethod {
					t.Errorf("wire request %s %s", req.Method, req.URL)
				}
				if req.Header.Get("Authorization") != "Bearer isolated-fixture-token" || req.Header.Get("X-WB-Session-ID") != "wbs-session" || req.Header.Get("Accept") != "application/json" {
					t.Error("missing or incorrect authorization and media headers")
				}
				if tc.wantMethod == "POST" {
					if req.Header.Get("Content-Type") != "application/json" {
						t.Error("mutation media type differs")
					}
					if err := json.NewDecoder(req.Body).Decode(&submitted); err != nil {
						t.Errorf("invalid mutation JSON: %v", err)
					}
					expectedEntry := tc.mutation.Entry
					if tc.op == "ack" && expectedEntry == "" {
						expectedEntry = tc.id
					}
					if submitted.Body != tc.mutation.Body || submitted.Entry != expectedEntry || submitted.Assignee != tc.mutation.Assignee ||
						submitted.Recommended != tc.mutation.Recommended || submitted.Task != tc.mutation.Task || submitted.Blocking != tc.mutation.Blocking {
						t.Errorf("the submitted mutation changed: %+v", submitted)
					}
				}
				if tc.op == "wait" {
					return response(http.StatusOK, `{"status":"answered","question":{"id":"q-id","state":"answered","answer":"yes"}}`), nil
				}
				switch tc.op {
				case "pending":
					return response(200, `{"counts":{"open":0,"blocking":0}}`), nil
				case "ask", "reply", "thread", "cancel", "answer", "read", "ack":
					id, state, receipt := "q-id", "pending", "q-id"
					if tc.op == "read" {
						receipt = tc.mutation.Entry
					}
					if tc.op == "cancel" {
						state = "cancelled"
					}
					if tc.op == "answer" {
						state = "answered"
					}
					return response(200, fmt.Sprintf(`{"question":{"id":%q,"state":%q,"terminal":%q,"answer":"yes"},"receipt":{"id":%q}}`, id, state, receipt, receipt)), nil
				default:
					return response(200, `{}`), nil
				}
			})
			got, err := c.Do(t.Context(), Request{Operation: tc.op, ID: tc.id, Session: tc.session, Page: tc.page, Timeout: tc.timeout, Mutation: tc.mutation})
			if err != nil || len(got.Body) == 0 {
				t.Fatalf("protocol result %+v: %v", got, err)
			}
			if tc.wantMethod == "POST" && (submitted.Key == "" || submitted.Key != got.Key || tc.mutation.Key != "" && got.Key != tc.mutation.Key) {
				t.Fatalf("submitted key %q result %q", submitted.Key, got.Key)
			}
		})
	}
}

func TestInvalidClientArgumentsNeverReachTheFixture(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(*http.Request) (*http.Response, error) {
		t.Error("invalid request reached the transport")
		return nil, ErrUnavailable
	})
	for _, req := range []Request{
		{Operation: "bind"}, {Operation: "thread", ID: "../outside"}, {Operation: "pending", ID: "unrelated-id"},
		{Operation: "pending", Session: "wbs-other"}, {Operation: "wait", ID: "q", Timeout: 26 * time.Second},
		{Operation: "wait", ID: "q", Timeout: time.Millisecond}, {Operation: "ack", ID: "q", Page: "page"},
		{Operation: "ask", Mutation: Mutation{Body: "missing retry key"}},
		{Operation: "ask", Mutation: Mutation{Key: "invalid/key", Body: "question"}},
		{Operation: "ask", Mutation: Mutation{Key: "key", Body: ""}},
		{Operation: "ask", Mutation: Mutation{Key: "key", Body: "\xff"}},
		{Operation: "ask", Mutation: Mutation{Key: "key", Body: strings.Repeat("x", 65537)}},
		{Operation: "ask", Mutation: Mutation{Key: "key", Body: strings.Repeat("\x01", 20000)}},
		{Operation: "ask", Mutation: Mutation{Key: "key", Body: "question", Entry: "wrong"}},
		{Operation: "reply", ID: "q", Mutation: Mutation{Key: "key", Body: "reply", Blocking: true}},
		{Operation: "ack", ID: "q", Mutation: Mutation{Entry: ".."}},
	} {
		if got, err := c.Do(t.Context(), req); !errors.Is(err, ErrUsage) || got.HTTPStatus != 0 {
			t.Errorf("%s returned %+v: %v", req.Operation, got, err)
		}
	}
}

func TestRedirectIsNeverFollowedAndBearerIsNotForwarded(t *testing.T) {
	t.Parallel()
	calls := 0
	c := testClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		r := response(http.StatusTemporaryRedirect, `{"error":"redirect"}`)
		r.Header.Set("Location", "http://127.0.0.1:1/other")
		return r, nil
	})
	got, err := c.Do(t.Context(), Request{Operation: "pending"})
	if !errors.Is(err, ErrUnavailable) || calls != 1 || got.HTTPStatus != http.StatusTemporaryRedirect {
		t.Fatalf("redirect followed, calls %d, result %+v: %v", calls, got, err)
	}
}

func TestUnavailableTransportPreservesTheExactMutationKeyAndDoesNotRetry(t *testing.T) {
	t.Parallel()
	calls := 0
	c := testClient(t, func(req *http.Request) (*http.Response, error) {
		calls++
		body, err := io.ReadAll(req.Body)
		if err != nil || !strings.Contains(string(body), `"key":"retry_me"`) {
			t.Errorf("unexpected request %q: %v", body, err)
		}
		return nil, errors.New("fixture connection interrupted")
	})
	input := Request{Operation: "ask", Mutation: Mutation{Key: "retry_me", Assignee: "agent", Body: "question"}}
	result, err := c.Do(t.Context(), input)
	if !errors.Is(err, ErrUnavailable) || calls != 1 || result.Key != input.Mutation.Key {
		t.Fatalf("interrupted submission %+v: %v, calls=%d", result, err, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) { return nil, req.Context().Err() })
	if got, err := c.Do(ctx, input); !errors.Is(err, ErrCancelled) || got.Key != input.Mutation.Key {
		t.Fatalf("cancelled submission %+v: %v", got, err)
	}
}

type responseReadFailure struct{}

func (responseReadFailure) Read([]byte) (int, error) {
	return 0, errors.New("fixture read interrupted")
}

func TestResponseOutcomesDistinguishConflictsDenialUnavailableAndWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, op, body, status string
		code                   int
		err                    error
	}{
		{"usage", "ask", `{"error":"invalid"}`, "invalid", 400, ErrUsage},
		{"denied", "pending", `{"question":{"body":"unauthorized"}}`, "denied", 403, ErrDenied},
		{"conflict", "answer", `{"question":{"state":"cancelled"}}`, "conflict", 409, ErrConflict},
		{"unavailable", "pending", `{"error":"backend unavailable"}`, "unavailable", 503, ErrUnavailable},
		{"capacity", "ask", `{"error":"capacity"}`, "capacity", 429, ErrCapacity},
		{"rate limit", "pending", `{"error":"rate_limited"}`, "unavailable", 429, ErrUnavailable},
		{"stale", "pending", `{"error":"stale"}`, "resync", 409, ErrResync},
		{"answered", "wait", `{"status":"answered","question":{"id":"q","state":"answered","answer":"yes"}}`, "answered", 200, nil},
		{"cancelled", "wait", `{"status":"cancelled","question":{"id":"q","state":"cancelled","answer":"yes"}}`, "cancelled", 200, ErrCancelled},
		{"timeout", "wait", `{"status":"timeout","question":{"id":"q","state":"pending","answer":"yes"}}`, "timeout", 200, ErrTimeout},
		{"bad wait", "wait", `{"status":"pending"}`, "", 200, ErrUnavailable},
		{"bad body", "pending", `null`, "", 200, ErrUnavailable},
		{"oversize", "pending", strings.Repeat("x", maxResponseBytes+1), "", 200, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := decodeResponse(response(tc.code, tc.body), Request{Operation: tc.op, ID: "q"}, Result{Key: "submitted"})
			if !errors.Is(err, tc.err) || out.Status != tc.status || out.HTTPStatus != tc.code {
				t.Fatalf("response %+v: %v", out, err)
			}
			if tc.status == "conflict" && !strings.Contains(string(out.Body), `"state":"cancelled"`) {
				t.Error("authorized terminal state was discarded")
			}
			if tc.status == "denied" && len(out.Body) != 0 {
				t.Error("denied body was exposed")
			}
		})
	}
	broken := &http.Response{StatusCode: 200, Body: io.NopCloser(responseReadFailure{})}
	if _, err := decodeResponse(broken, Request{Operation: "history"}, Result{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("response read failure: %v", err)
	}
}

func TestFailedRequestConstructionDoesNotSendBearer(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(*http.Request) (*http.Response, error) {
		t.Error("invalid transport authority reached RoundTrip")
		return nil, ErrUnavailable
	})
	c.base.Host = "127.0.0.1:invalid-port"
	if out, err := c.Do(t.Context(), Request{Operation: "pending"}); !errors.Is(err, ErrUsage) || out.HTTPStatus != 0 {
		t.Fatalf("bad request construction %+v: %v", out, err)
	}
}

func TestReadAndAckRetriesUseTheSamePrepaidEffectKeys(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(r *http.Request) (*http.Response, error) {
		var m Mutation
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || m.Entry == "" || m.Key == "" {
			t.Errorf("missing exact consumption identity %+v: %v", m, err)
		}
		return response(http.StatusOK, fmt.Sprintf(`{"question":{"id":"q"},"receipt":{"id":%q}}`, m.Entry)), nil
	})
	seen := map[string]string{}
	for _, r := range []Request{
		{Operation: "read", ID: "q"}, {Operation: "read", ID: "q", Mutation: Mutation{Entry: "q"}},
		{Operation: "read", ID: "q", Mutation: Mutation{Entry: "reply"}},
		{Operation: "ack", ID: "q"}, {Operation: "ack", ID: "q", Mutation: Mutation{Entry: "q"}},
	} {
		got, err := c.Do(t.Context(), r)
		if err != nil || got.Key == "" {
			t.Fatalf("%+v: %v", got, err)
		}
		entry := r.Mutation.Entry
		if entry == "" {
			entry = r.ID
		}
		identity := r.Operation + "/" + entry
		if prior := seen[identity]; prior != "" && prior != got.Key {
			t.Fatalf("unstable retry key for %s", identity)
		}
		for item, key := range seen {
			if item != identity && key == got.Key {
				t.Fatalf("unrelated effects share a request key: %s and %s", item, identity)
			}
		}
		seen[identity] = got.Key
	}
}

func TestIncompleteSuccessEnvelopePreservesTheRetryKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ op, body string }{
		{"ask", `{}`}, {"ask", `{"error":"unavailable","question":{"id":"q","state":"pending"},"receipt":{"id":"q"}}`},
		{"ask", `{"question":{"id":"q","state":"pending"}}`},
		{"ask", `{"question":{"id":"other","state":"pending"},"receipt":{"id":"q"}}`},
		{"answer", `{"question":{"id":"q","state":"answered","terminal":"another","answer":"yes"},"receipt":{"id":"terminal"}}`},
		{"wait", `{"status":"answered","question":{"id":"other","state":"answered","answer":"yes"}}`},
		{"wait", `{"status":"answered","question":{"id":"q","state":"answered"}}`},
		{"wait", `{"status":"answered"}`},
		{"ack", `{"question":{"id":"q"},"receipt":{"id":"other"}}`},
	} {
		got, err := decodeResponse(response(200, tc.body), Request{Operation: tc.op, ID: "q"}, Result{Key: "retry-me"})
		if !errors.Is(err, ErrUnavailable) || got.Key != "retry-me" || len(got.Body) != 0 {
			t.Errorf("%s: %+v %v", tc.op, got, err)
		}
	}
}
