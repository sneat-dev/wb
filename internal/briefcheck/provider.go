package briefcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"sort"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

// Provider asks one decision model every question about one brief. Each
// provider kind is one implementation, selected by the profile in
// NewProvider.
type Provider interface {
	Ask(ctx context.Context, brief string, questions Questions) (Response, error)
}

// Answer is one model's raw answer to one question: P is the probability of
// yes for a noul question; Score and Probabilities are set for a score one.
type Answer struct {
	Type          string             `json:"type"`
	P             *float64           `json:"p,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// Response is what one call produced. Attempts and HTTPStatus are filled in
// even when the call fails, so a failure is recorded with its facts.
type Response struct {
	Answers map[string]Answer
	// Snapshot is the model version the API reports it used.
	Snapshot string
	// RequestSHA256 is the digest of the exact request body sent, so a record
	// proves what the model saw. Empty when nothing was sent.
	RequestSHA256 string
	HTTPStatus    int
	// Attempts is every request sent, with what each reported it used.
	Attempts []Attempt
}

// Error classes recorded for a failed provider call.
const (
	ClassMissingKey = "missing_key"
	ClassNetwork    = "network"
	ClassHTTPStatus = "http_status"
	ClassMalformed  = "malformed"
	ClassTimeout    = "timeout"
)

// ProviderError is a failed call with a stable class for the stats store.
// Message never contains the key.
type ProviderError struct {
	Class   string
	Message string
}

func (err *ProviderError) Error() string { return err.Message }

// HTTPDoer is the HTTP seam: tests substitute a fake, so no test reaches the
// network.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// ProviderDeps are the effects providers use.
type ProviderDeps struct {
	HTTP   HTTPDoer
	Getenv func(string) string
}

// DefaultProviderDeps are the production effects. The client refuses every
// redirect: Go replays most request headers (Gemini's x-goog-api-key among
// them) to a redirect target, and no decision API needs one.
func DefaultProviderDeps() ProviderDeps {
	return ProviderDeps{HTTP: &http.Client{CheckRedirect: refuseRedirect}, Getenv: os.Getenv}
}

func refuseRedirect(request *http.Request, _ []*http.Request) error {
	return fmt.Errorf("redirect refused to %s", request.URL.Host)
}

// NewProvider selects the adapter for a profile's provider.
func NewProvider(profile wbconfig.DecisionProfile, deps ProviderDeps) (Provider, error) {
	var kind httpKind
	switch profile.Provider {
	case wbconfig.DecisionProviderGemini:
		kind = geminiKind
	case wbconfig.DecisionProviderTypesafe:
		kind = typesafeKind
	default:
		return nil, fmt.Errorf("decision provider %q is not supported", profile.Provider)
	}
	return &httpProvider{kind: kind, model: profile.Model, keyEnv: profile.APIKeyEnv, client: deps.HTTP, getenv: deps.Getenv}, nil
}

// validateAnswers holds a reply to the standard exactly: an answer for every
// question and for nothing else, each of the question's type, a noul answer
// a probability in range and no score, a score answer a score and no
// probability. A violation is a failed voter, never a silent vote.
func validateAnswers(questions Questions, answers map[string]Answer) error {
	asked := map[string]bool{}
	for _, question := range questions.List {
		asked[question.Key] = true
		answer, ok := answers[question.Key]
		switch {
		case !ok:
			return fmt.Errorf("no answer for %s", question.Key)
		case answer.Type != question.Type:
			return fmt.Errorf("answer for %s has type %q, not %q", question.Key, answer.Type, question.Type)
		case question.Type == TypeNoul && (answer.P == nil || *answer.P < 0 || *answer.P > 1):
			return fmt.Errorf("answer for %s has no probability between 0 and 1", question.Key)
		case question.Type == TypeNoul && (answer.Score != nil || answer.Probabilities != nil):
			return fmt.Errorf("answer for %s carries a score", question.Key)
		case question.Type == TypeScore && answer.Score == nil:
			return fmt.Errorf("answer for %s has no score", question.Key)
		case question.Type == TypeScore && answer.P != nil:
			return fmt.Errorf("answer for %s carries a probability", question.Key)
		}
	}
	extra := make([]string, 0)
	for key := range answers {
		if !asked[key] {
			extra = append(extra, key)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return fmt.Errorf("answer for a question that was not asked: %q", extra[0])
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
