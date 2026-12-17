package briefcheck

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

const testKey = "sk-test-0123456789abcdef"

// fakeHTTP answers requests from a queue of canned replies and records what
// it was sent. It never reaches the network.
type fakeHTTP struct {
	mu       sync.Mutex
	replies  []fakeReply
	requests []*http.Request
	bodies   []string
}

type fakeReply struct {
	status int
	body   string
	err    error
	broken bool
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (brokenBody) Close() error             { return nil }

func (fake *fakeHTTP) Do(request *http.Request) (*http.Response, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	body, _ := io.ReadAll(request.Body)
	fake.requests = append(fake.requests, request)
	fake.bodies = append(fake.bodies, string(body))
	reply := fake.replies[0]
	if len(fake.replies) > 1 {
		fake.replies = fake.replies[1:]
	}
	if reply.err != nil {
		return nil, reply.err
	}
	if reply.broken {
		return &http.Response{StatusCode: http.StatusOK, Body: brokenBody{}}, nil
	}
	return &http.Response{StatusCode: reply.status, Body: io.NopCloser(strings.NewReader(reply.body))}, nil
}

const goodReply = `{"model": "jev-1.14.0", "answers": {
  "P_goal": {"type": "noul", "noul": 0.91},
  "P_ac": {"type": "noul", "noul": 0.2},
  "overall": {"type": "score", "score": 1.5, "probabilities": {"0": 0.1, "1": 0.9}}},
  "usage": {"input_tokens": 706, "output_tokens": 21, "total_input_tokens": 1552, "total_output_tokens": 3, "input_tokens_by_modality": [{"tokens": 1552}]}}`

func providerFor(t *testing.T, provider string, fake *fakeHTTP, env map[string]string) Provider {
	t.Helper()
	built, err := NewProvider(wbconfig.DecisionProfile{Provider: provider, Model: "model-x", APIKeyEnv: "TEST_KEY"}, ProviderDeps{
		HTTP: fake, Getenv: func(name string) string { return env[name] },
	})
	if err != nil {
		t.Fatal(err)
	}
	return built
}

func keyEnv() map[string]string { return map[string]string{"TEST_KEY": testKey} }

func TestTypesafeSendsTheBriefAsStateWithABearerKey(t *testing.T) {
	t.Parallel()
	fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: goodReply}}}
	questions := mustQuestions(t, testStandard)
	response, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "the brief", questions)
	if err != nil {
		t.Fatal(err)
	}
	request := fake.requests[0]
	if request.URL.String() != TypesafeEndpoint || request.Method != http.MethodPost || request.Header.Get("Authorization") != "Bearer "+testKey || request.Header.Get("Content-Type") != "application/json" || request.Header.Get("x-goog-api-key") != "" {
		t.Fatalf("request = %s %s %v", request.Method, request.URL, request.Header)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(fake.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if string(body["model"]) != `"model-x"` || string(body["state"]) != `{"brief":"the brief"}` || string(body["questions"]) != string(requestQuestions(questions, false)) {
		t.Fatalf("body = %s", fake.bodies[0])
	}
	if response.Snapshot != "jev-1.14.0" || *response.Attempts[0].InputTokens != 706 || *response.Attempts[0].OutputTokens != 21 || response.Attempts[0].CachedInputTokens != nil || response.Attempts[0].ReasoningTokens != nil || response.HTTPStatus != 200 || len(response.Attempts) != 1 || response.RequestSHA256 != sha256Hex([]byte(fake.bodies[0])) {
		t.Fatalf("response = %+v", response)
	}
	if *response.Answers["P_goal"].P != 0.91 || *response.Answers["overall"].Score != 1.5 || response.Answers["overall"].Probabilities["1"] != 0.9 {
		t.Fatalf("answers = %+v", response.Answers)
	}
}

func TestGeminiSendsTheBriefAsTextInputWithFoldedCriteria(t *testing.T) {
	t.Parallel()
	fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: goodReply}}}
	questions := mustQuestions(t, testStandard)
	response, err := providerFor(t, wbconfig.DecisionProviderGemini, fake, keyEnv()).Ask(context.Background(), "the brief", questions)
	if err != nil {
		t.Fatal(err)
	}
	request := fake.requests[0]
	if request.URL.String() != GeminiEndpoint || request.Header.Get("x-goog-api-key") != testKey || request.Header.Get("Authorization") != "" {
		t.Fatalf("request = %s %v", request.URL, request.Header)
	}
	var body struct {
		Model     string                    `json:"model"`
		Input     []map[string]string       `json:"input"`
		Questions map[string]map[string]any `json:"questions"`
		State     any                       `json:"state"`
	}
	if err := json.Unmarshal([]byte(fake.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != "model-x" || body.State != nil || len(body.Input) != 1 || body.Input[0]["type"] != "text" || body.Input[0]["text"] != "brief:\nthe brief" {
		t.Fatalf("body = %s", fake.bodies[0])
	}
	goal := body.Questions["P_goal"]
	if _, ok := goal["criteria"]; ok || !strings.Contains(goal["instructions"].(string), "\nAnswer yes when: symptom and target named\nAnswer no when: only an issue number") {
		t.Fatalf("goal = %#v", goal)
	}
	if body.Questions["overall"]["criteria"] == nil {
		t.Fatalf("score criteria dropped: %#v", body.Questions["overall"])
	}
	if response.Snapshot != "jev-1.14.0" || *response.Attempts[0].InputTokens != 1552 || *response.Attempts[0].OutputTokens != 3 {
		t.Fatalf("response = %+v", response)
	}
}

func TestOverloadedProviderIsRetriedExactlyOnce(t *testing.T) {
	t.Parallel()
	fake := &fakeHTTP{replies: []fakeReply{{status: 529, body: `{"error": "overloaded"}`}, {status: 200, body: goodReply}}}
	response, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	if err != nil || len(response.Attempts) != 2 || response.Attempts[0].HTTPStatus != 529 || len(fake.requests) != 2 || fake.bodies[0] != fake.bodies[1] {
		t.Fatalf("response = %+v, err = %v, requests = %d", response, err, len(fake.requests))
	}
	fake = &fakeHTTP{replies: []fakeReply{{status: 529, body: `{"error": "overloaded"}`}}}
	response, err = providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Class != ClassHTTPStatus || err.Error() != "HTTP 529" || providerErr.Detail != "overloaded" || len(response.Attempts) != 2 || response.HTTPStatus != 529 || len(fake.requests) != 2 {
		t.Fatalf("response = %+v, err = %v", response, err)
	}
}

func TestProviderFailuresAreClassifiedAndNeverCarryTheKey(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 250)
	// Round 2 ruling 9: the message is fixed text; what the provider or the
	// transport said is kept, redacted and bounded, as the private detail.
	cases := map[string]struct {
		reply  fakeReply
		class  string
		want   string
		detail string
	}{
		"unauthorized":    {fakeReply{status: 401, body: `{"error": {"message": "bad key ` + testKey + `"}}`}, ClassHTTPStatus, "HTTP 401", "bad key [redacted]"},
		"long message":    {fakeReply{status: 422, body: `{"error": "` + long + `"}`}, ClassHTTPStatus, "HTTP 422", strings.Repeat("x", 200) + "..."},
		"blank message":   {fakeReply{status: 429, body: `{"error": {"message": "  "}}`}, ClassHTTPStatus, "HTTP 429", ""},
		"non-JSON error":  {fakeReply{status: 500, body: `<html>quoted brief</html>`}, ClassHTTPStatus, "HTTP 500", ""},
		"network":         {fakeReply{err: errors.New("dial failed with " + testKey)}, ClassNetwork, "network error", "[redacted]"},
		"broken body":     {fakeReply{broken: true}, ClassNetwork, "network error", "read reply: connection reset"},
		"unreadable JSON": {fakeReply{status: 200, body: `{"answers": [`}, ClassMalformed, "malformed reply", "not one JSON value"},
		// Round 2 ruling 1: a reply over the limit is refused whole, never
		// cut to a prefix that might parse.
		"too large": {fakeReply{status: 200, body: goodReply + strings.Repeat(" ", maxResponseBytes)}, ClassMalformed, "malformed reply", "reply larger than the limit"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeHTTP{replies: []fakeReply{test.reply}}
			response, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
			var providerErr *ProviderError
			if !errors.As(err, &providerErr) || providerErr.Class != test.class || err.Error() != test.want || !strings.Contains(providerErr.Detail, test.detail) || strings.Contains(providerErr.Detail, testKey) {
				t.Fatalf("error = %#v, want class %s containing %q", err, test.class, test.want)
			}
			// Ruling 8: a failed call is still an attempt that is accounted.
			if len(response.Attempts) == 0 {
				t.Fatalf("a failed call recorded no attempt: %+v", response)
			}
		})
	}
}

func TestProviderWithoutItsKeySendsNothing(t *testing.T) {
	t.Parallel()
	fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: goodReply}}}
	response, err := providerFor(t, wbconfig.DecisionProviderGemini, fake, map[string]string{}).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Class != ClassMissingKey || err.Error() != "TEST_KEY is not set" || len(fake.requests) != 0 || response.RequestSHA256 != "" {
		t.Fatalf("err = %v, requests = %d", err, len(fake.requests))
	}
}

func TestProviderToleratesMissingOrNonIntegerUsage(t *testing.T) {
	t.Parallel()
	for _, usage := range []string{`{}`, `{"input_tokens": 1.5}`, `{"input_tokens": "many"}`, `{"input_tokens": -3}`} {
		fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: `{"answers": {}, "usage": ` + usage + `}`}}}
		response, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
		if err != nil || response.Attempts[0].InputTokens != nil {
			t.Fatalf("usage %s: response = %+v, err = %v", usage, response, err)
		}
	}
}

func TestProviderReportsAnUnbuildableRequest(t *testing.T) {
	t.Parallel()
	provider := &httpProvider{kind: typesafeKind, endpoint: "http://bad host/", model: "m", keyEnv: "K", client: &fakeHTTP{}, getenv: func(string) string { return testKey }}
	var providerErr *ProviderError
	if _, err := provider.Ask(context.Background(), "b", mustQuestions(t, testStandard)); !errors.As(err, &providerErr) || !strings.Contains(providerErr.Detail, "invalid") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewProviderRefusesProvidersThatDoNotVote(t *testing.T) {
	t.Parallel()
	if _, err := NewProvider(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex}, DefaultProviderDeps()); err == nil || !strings.Contains(err.Error(), `"codex" is not supported`) {
		t.Fatalf("err = %v", err)
	}
	if deps := DefaultProviderDeps(); deps.HTTP == nil || deps.Getenv == nil {
		t.Fatalf("default deps = %+v", deps)
	}
}
