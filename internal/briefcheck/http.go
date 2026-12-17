package briefcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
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

type httpReply struct {
	Model   string `json:"model"`
	Answers map[string]struct {
		Type          string             `json:"type"`
		Noul          *float64           `json:"noul"`
		Score         *float64           `json:"score"`
		Probabilities map[string]float64 `json:"probabilities"`
	} `json:"answers"`
}

func (provider *httpProvider) Ask(ctx context.Context, brief string, questions Questions) (Response, error) {
	key := provider.getenv(provider.keyEnv)
	if strings.TrimSpace(key) == "" {
		return Response{}, &ProviderError{Class: ClassMissingKey, Message: provider.keyEnv + " is not set"}
	}
	response, err := provider.ask(ctx, key, brief, questions)
	if err != nil {
		err.Message = redact(err.Message, key)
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
		if err != nil {
			return response, &ProviderError{Class: ClassNetwork, Message: err.Error()}
		}
		response.HTTPStatus = status
		if status == statusOverloaded && len(response.Attempts) == 1 {
			continue
		}
		if status != http.StatusOK {
			return response, &ProviderError{Class: ClassHTTPStatus, Message: fmt.Sprintf("HTTP %d%s", status, providerMessage(reply, key))}
		}
		raw = reply
		break
	}
	if err := checkStrictJSON(raw); err != nil {
		return response, &ProviderError{Class: ClassMalformed, Message: "unreadable reply: " + err.Error()}
	}
	var decoded httpReply
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return response, &ProviderError{Class: ClassMalformed, Message: "unreadable reply: " + err.Error()}
	}
	// Every string the provider returned is redacted before it can reach
	// output, an error message or the store.
	answers := map[string]Answer{}
	for name, answer := range decoded.Answers {
		var levels map[string]float64
		if answer.Probabilities != nil {
			levels = map[string]float64{}
			for level, p := range answer.Probabilities {
				levels[redact(level, key)] = p
			}
		}
		answers[redact(name, key)] = Answer{Type: redact(answer.Type, key), P: answer.Noul, Score: answer.Score, Probabilities: levels}
	}
	response.Answers = answers
	response.Snapshot = bounded(decoded.Model, key, maxSnapshotBytes)
	return response, nil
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
	reply, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("read reply: %w", err)
	}
	return response.StatusCode, reply, nil
}

// providerMessage extracts a short error message from an error reply. The
// raw body is never echoed: a validation error may quote the request. The key
// is redacted before the message is cut.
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
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	return ": " + bounded(message, key, 200)
}
