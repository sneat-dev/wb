package briefcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
)

// Endpoints of the HTTP decision providers.
const (
	GeminiEndpoint   = "https://generativelanguage.googleapis.com/v1beta/decisions"
	TypesafeEndpoint = "https://api.typesafe.ai/v1/systemone"
)

// statusOverloaded is the "overloaded" status Typesafe documents; one retry
// is worth it, more would only add load.
const statusOverloaded = 529

// maxResponseBytes bounds a provider reply held in memory.
const maxResponseBytes = 4 << 20

// maxSnapshotBytes bounds the model snapshot a reply reports.
const maxSnapshotBytes = 200

// redacted replaces the key wherever a provider-returned string carries it.
const redacted = "[redacted]"

// redact removes every occurrence of key from text. It runs before any
// truncation, so a cut can never leave a fragment of the key.
func redact(text, key string) string { return strings.ReplaceAll(text, key, redacted) }

// bounded redacts, then cuts text to limit bytes.
func bounded(text, key string, limit int) string {
	text = redact(text, key)
	if len(text) > limit {
		return text[:limit] + "..."
	}
	return text
}

// cleanSnapshot is the model snapshot a reply reports, made safe to print:
// control characters and newlines dropped, the key redacted, the length
// bounded.
func cleanSnapshot(snapshot, key string) string {
	snapshot = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, snapshot)
	return bounded(snapshot, key, maxSnapshotBytes)
}

// errReplyTooLarge is a reply over maxResponseBytes. It is refused whole,
// never cut to a prefix that might parse.
var errReplyTooLarge = errors.New("reply larger than the limit")

// httpKind is everything that differs between the HTTP providers: the
// request body, the auth header and where the reply reports input tokens.
type httpKind struct {
	endpoint string
	// foldCriteria moves a noul question's criteria into its instructions,
	// for a provider that rejects criteria on noul questions.
	foldCriteria bool
	body         func(model, brief string, questions json.RawMessage) any
	authorize    func(request *http.Request, key string)
	usage        usageFields
}

var geminiKind = httpKind{
	endpoint:     GeminiEndpoint,
	foldCriteria: true,
	body: func(model, brief string, questions json.RawMessage) any {
		return map[string]any{
			"model":     model,
			"input":     []map[string]string{{"type": "text", "text": "brief:\n" + brief}},
			"questions": questions,
		}
	},
	authorize: func(request *http.Request, key string) { request.Header.Set("x-goog-api-key", key) },
	// The decisions API reports total_input_tokens and total_output_tokens;
	// cached and thought counts are read when it reports them.
	usage: usageFields{input: "total_input_tokens", cached: "total_cached_tokens", output: "total_output_tokens", reasoning: "total_thought_tokens"},
}

var typesafeKind = httpKind{
	endpoint: TypesafeEndpoint,
	body: func(model, brief string, questions json.RawMessage) any {
		return map[string]any{"model": model, "state": map[string]string{"brief": brief}, "questions": questions}
	},
	authorize: func(request *http.Request, key string) { request.Header.Set("Authorization", "Bearer "+key) },
	// systemone reports input_tokens and output_tokens only.
	usage: usageFields{input: "input_tokens", output: "output_tokens"},
}

// httpProvider calls one HTTP decision API. The key is read from the named
// environment variable for each call and appears in nothing but the request
// header: every error it returns is scrubbed of it.
type httpProvider struct {
	kind   httpKind
	model  string
	keyEnv string
	client HTTPDoer
	getenv func(string) string
	// endpoint overrides kind.endpoint in tests.
	endpoint string
}

func (provider *httpProvider) Ask(ctx context.Context, brief string, questions Questions) (Response, error) {
	key := provider.getenv(provider.keyEnv)
	if strings.TrimSpace(key) == "" {
		return Response{}, &ProviderError{Class: ClassMissingKey, Message: provider.keyEnv + " is not set"}
	}
	response, err := provider.ask(ctx, key, brief, questions)
	if err != nil {
		err.Detail = redact(err.Detail, key)
		return response, err
	}
	return response, nil
}

func (provider *httpProvider) ask(ctx context.Context, key, brief string, questions Questions) (Response, *ProviderError) {
	// The body is maps, strings and an already-valid RawMessage, so encoding
	// cannot fail.
	body, _ := json.Marshal(provider.kind.body(provider.model, brief, requestQuestions(questions, provider.kind.foldCriteria)))
	response := Response{RequestSHA256: sha256Hex(body)}
	var raw []byte
	for {
		status, reply, err := provider.post(ctx, key, body)
		response.Attempts = append(response.Attempts, Attempt{HTTPStatus: status, Usage: replyUsage(reply, provider.kind.usage)})
		if errors.Is(err, errReplyTooLarge) {
			return response, &ProviderError{Class: ClassMalformed, Message: "malformed reply", Detail: err.Error()}
		}
		if err != nil {
			return response, &ProviderError{Class: ClassNetwork, Message: "network error", Detail: err.Error()}
		}
		response.HTTPStatus = status
		if status == statusOverloaded && len(response.Attempts) == 1 {
			continue
		}
		if status != http.StatusOK {
			return response, &ProviderError{Class: ClassHTTPStatus, Message: fmt.Sprintf("HTTP %d", status), Detail: providerMessage(reply, key)}
		}
		raw = reply
		break
	}
	snapshot, answers, err := parseReply(raw)
	if err != nil {
		return response, &ProviderError{Class: ClassMalformed, Message: "malformed reply", Detail: err.Error()}
	}
	// A reply that redaction would change is refused rather than redacted:
	// nothing it says can be trusted to mean what it would without the key.
	if bytes.Contains(raw, []byte(key)) || strings.Contains(snapshot, key) {
		return response, &ProviderError{Class: ClassMalformed, Message: "malformed reply", Detail: "the reply contains the key"}
	}
	response.Answers = answers
	response.Snapshot = cleanSnapshot(snapshot, key)
	return response, nil
}

// parseReply reads a decision reply by exact field names, case included,
// before anything is redacted or kept: the top level holds answers and
// optionally model and usage; each answer its type and the fields the two
// APIs return. validateAnswers then holds the answers to the standard.
func parseReply(raw []byte) (string, map[string]Answer, error) {
	if err := checkStrictJSON(raw); err != nil {
		return "", nil, fmt.Errorf("not one JSON value: %w", err)
	}
	top, err := objectFields(raw, []string{"answers"}, []string{"model", "usage"})
	if err != nil {
		return "", nil, fmt.Errorf("reply: %w", err)
	}
	var snapshot string
	if model, ok := top["model"]; ok && json.Unmarshal(model, &snapshot) != nil {
		return "", nil, errors.New("reply: model is not a string")
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(top["answers"], &entries) != nil || entries == nil {
		return "", nil, errors.New("reply: answers is not an object")
	}
	answers := map[string]Answer{}
	for name, entry := range entries {
		fields, err := objectFields(entry, []string{"type"}, []string{"noul", "score", "confidence", "legend", "probabilities"})
		if err != nil {
			return "", nil, fmt.Errorf("answer: %w", err)
		}
		if hasNull(entry) {
			return "", nil, errors.New("answer: a field is null")
		}
		var answer Answer
		for field, target := range map[string]any{"type": &answer.Type, "noul": &answer.P, "score": &answer.Score, "probabilities": &answer.Probabilities, "confidence": &answer.Confidence, "legend": &answer.Legend} {
			if value, ok := fields[field]; ok && (string(value) == "null" || json.Unmarshal(value, target) != nil) {
				return "", nil, errors.New("answer: a field has the wrong type")
			}
		}
		answers[name] = answer
	}
	return snapshot, answers, nil
}

// hasNull reports whether an answer holds a JSON null at any depth. Go decodes
// a null map value as its zero value, which would invent a probability or a
// legend the model never gave, so any null makes the reply malformed.
func hasNull(raw json.RawMessage) bool {
	var value any
	_ = json.Unmarshal(raw, &value)
	return containsNull(value)
}

func containsNull(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case map[string]any:
		for _, item := range v {
			if containsNull(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if containsNull(item) {
				return true
			}
		}
	}
	return false
}

// replyUsage reads the usage object of any reply, an error reply included;
// a reply without one leaves every count unknown.
func replyUsage(reply []byte, fields usageFields) Usage {
	var shape struct {
		Usage map[string]any `json:"usage"`
	}
	decoder := json.NewDecoder(bytes.NewReader(reply))
	decoder.UseNumber()
	_ = decoder.Decode(&shape)
	return usageFrom(shape.Usage, fields)
}

func (provider *httpProvider) post(ctx context.Context, key string, body []byte) (int, []byte, error) {
	endpoint := provider.endpoint
	if endpoint == "" {
		endpoint = provider.kind.endpoint
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	provider.kind.authorize(request, key)
	response, err := provider.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	reply, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, fmt.Errorf("read reply: %w", err)
	}
	if len(reply) > maxResponseBytes {
		return response.StatusCode, nil, errReplyTooLarge
	}
	return response.StatusCode, reply, nil
}

// providerMessage extracts a short error message from an error reply for the
// private record only; ordinary output shows the status alone. The raw body
// is never kept: a validation error may quote the request. The key is
// redacted before the message is cut.
func providerMessage(reply []byte, key string) string {
	var shapes struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(reply, &shapes) != nil {
		return ""
	}
	message := ""
	switch value := shapes.Error.(type) {
	case string:
		message = value
	case map[string]any:
		message, _ = value["message"].(string)
	}
	return bounded(strings.TrimSpace(message), key, 200)
}
