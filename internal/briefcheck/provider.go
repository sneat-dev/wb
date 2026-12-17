package briefcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"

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
	// Confidence and Legend are read only to check them.
	Confidence *float64          `json:"-"`
	Legend     map[string]string `json:"-"`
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
// Message is fixed text safe for ordinary output; Detail, redacted and
// bounded, goes to the private record only. Neither contains the key.
type ProviderError struct {
	Class   string
	Message string
	Detail  string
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
// a probability in range and no score, a score answer a score within the
// question's levels (0 to the last level's index), level probabilities only
// for those levels, and no probability of yes. A violation is a failed voter,
// never a silent vote. Errors name only the standard's own question keys.
func validateAnswers(questions Questions, answers map[string]Answer) error {
	for _, question := range questions.List {
		answer, ok := answers[question.Key]
		switch {
		case !ok:
			return fmt.Errorf("no answer for %s", question.Key)
		case answer.Type != question.Type:
			return fmt.Errorf("answer for %s has the wrong type", question.Key)
		case question.Type == TypeNoul && (answer.P == nil || *answer.P < 0 || *answer.P > 1):
			return fmt.Errorf("answer for %s has no probability between 0 and 1", question.Key)
		case answer.Confidence != nil && (*answer.Confidence < 0 || *answer.Confidence > 1):
			return fmt.Errorf("answer for %s has a confidence outside 0 to 1", question.Key)
		case question.Type == TypeNoul && (answer.Score != nil || answer.Probabilities != nil || answer.Legend != nil):
			return fmt.Errorf("answer for %s carries a score", question.Key)
		case question.Type == TypeScore && (answer.Score == nil || *answer.Score < 0 || *answer.Score > float64(len(question.Levels)-1)):
			return fmt.Errorf("answer for %s has no score between 0 and %d", question.Key, len(question.Levels)-1)
		case question.Type == TypeScore && answer.P != nil:
			return fmt.Errorf("answer for %s carries a probability", question.Key)
		case question.Type == TypeScore && !levelProbabilities(answer.Probabilities, answer.Legend, len(question.Levels)):
			return fmt.Errorf("answer for %s has level probabilities or legend text off its levels", question.Key)
		}
	}
	if len(answers) != len(questions.List) {
		return errors.New("answer to a question that was not asked")
	}
	return nil
}

// levelProbabilities accepts probabilities and legend text keyed by level
// index, "0" to the last level, each probability between 0 and 1.
func levelProbabilities(probabilities map[string]float64, legend map[string]string, levels int) bool {
	isLevel := func(level string) bool {
		index, err := strconv.Atoi(level)
		return err == nil && strconv.Itoa(index) == level && index >= 0 && index < levels
	}
	for level, p := range probabilities {
		if !isLevel(level) || p < 0 || p > 1 {
			return false
		}
	}
	for level, text := range legend {
		if !isLevel(level) || text == "" {
			return false
		}
	}
	return true
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
