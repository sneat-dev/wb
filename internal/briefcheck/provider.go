package briefcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"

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
	Answers     map[string]Answer
	InputTokens *int
	// Snapshot is the model version the API reports it used.
	Snapshot string
	// RequestSHA256 is the digest of the exact request body sent, so a record
	// proves what the model saw. Empty when nothing was sent.
	RequestSHA256 string
	HTTPStatus    int
	Attempts      int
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

// DefaultProviderDeps are the production effects.
func DefaultProviderDeps() ProviderDeps {
	return ProviderDeps{HTTP: http.DefaultClient, Getenv: os.Getenv}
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

// validateAnswers requires an in-range answer of the right type for every
// question, so a partial reply is a failed provider, never a silent vote.
func validateAnswers(questions Questions, answers map[string]Answer) error {
	for _, question := range questions.List {
		answer, ok := answers[question.Key]
		switch {
		case !ok:
			return fmt.Errorf("no answer for %s", question.Key)
		case question.Type == TypeNoul && (answer.P == nil || *answer.P < 0 || *answer.P > 1):
			return fmt.Errorf("answer for %s has no probability between 0 and 1", question.Key)
		case question.Type == TypeScore && answer.Score == nil:
			return fmt.Errorf("answer for %s has no score", question.Key)
		}
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
