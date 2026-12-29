//go:build e2e

package messageboardclient

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestE2EIsolatedClientUsesTheLiteralLoopbackDecisionFixture(t *testing.T) {
	t.Parallel()
	const token = "agent-session-fixture"
	requests := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("X-WB-Session-ID") != "wbs-fixture" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"missing session credential"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		requests <- r.Method + " " + r.URL.RequestURI()
		switch r.URL.Path {
		case "/v0/cockpit/messageboard/test-space/ask":
			var request Mutation
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Key != "request-key" || request.Body != "Question?" {
				t.Errorf("unexpected ask %+v: %v", request, err)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"question":{"id":"question-1","state":"pending"},"receipt":{"id":"question-1","replay":false}}`)
		case "/v0/cockpit/messageboard/test-space/threads/question-1/wait":
			_, _ = io.WriteString(w, `{"status":"answered","question":{"id":"question-1","state":"answered","answer":"Yes"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(server.Close)

	c, err := New(Config{BaseURL: server.URL, SpaceID: "test-space", SessionID: "wbs-fixture", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Do(t.Context(), Request{Operation: "ask", Mutation: Mutation{Key: "request-key", Body: "Question?", Assignee: "local-peer"}})
	if err != nil || got.HTTPStatus != http.StatusOK || got.Key != "request-key" {
		t.Fatalf("ask result %+v: %v", got, err)
	}
	wake, err := c.Do(t.Context(), Request{Operation: "wait", ID: "question-1", Timeout: time.Second})
	if err != nil || wake.Status != "answered" || wake.HTTPStatus != http.StatusOK {
		t.Fatalf("wait result %+v: %v", wake, err)
	}
	if ask, wait := <-requests, <-requests; ask != "POST /v0/cockpit/messageboard/test-space/ask" || wait != "GET /v0/cockpit/messageboard/test-space/threads/question-1/wait?timeout=1" {
		t.Fatalf("unexpected requests %q and %q", ask, wait)
	}
	otherClient, err := New(Config{BaseURL: server.URL, SpaceID: "test-space", SessionID: "wbs-other", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := otherClient.Do(t.Context(), Request{Operation: "pending"}); !errors.Is(err, ErrDenied) || len(out.Body) != 0 {
		t.Fatalf("denied fixture result %+v: %v", out, err)
	}
}
