package briefcheck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

// Ruling 4 and Astra B3: a document is one JSON value with no repeated key.
func TestStrictJSONRejectsTrailingDataAndRepeatedKeys(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{`{}`, ` {"a": [1, {"b": null}], "c": "d"} `, `[1, 2]`, `"text"`} {
		if err := checkStrictJSON([]byte(valid)); err != nil {
			t.Fatalf("%s: %v", valid, err)
		}
	}
	cases := map[string]string{
		`{"a": 1} garbage`:        "trailing data",
		`{"a": 1}{}`:              "trailing data",
		`{"a": 1, "a": 2}`:        "repeated key",
		`{"x": {"a": 1, "a": 1}}`: "repeated key",
		`[{"a": 1, "a": 2}]`:      "repeated key",
		`{1: 2}`:                  "member name must be a string",
		`{"a": 1`:                 "unexpected end",
		``:                        "EOF",
	}
	for raw, want := range cases {
		// Round 2 ruling 9: the message never quotes a provider's key.
		if err := checkStrictJSON([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), `"a"`) {
			t.Fatalf("%q: err = %v, want %q", raw, err, want)
		}
	}
}

// Round 1 ruling 4 and round 2 ruling 1: a reply is read by exact field
// names before anything is kept. Trailing data, a repeated key, a field that
// differs from the schema only in case (which encoding/json would have
// matched), an unknown field or a field of the wrong type fails the voter
// with a fixed message, never a vote.
func TestProviderRejectsAnyReplyOffItsExactSchema(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"trailing":           goodReply + ` {"answers": {}}`,
		"repeated":           `{"answers": {"P_goal": {"type": "noul", "noul": 0.1, "noul": 0.9}}}`,
		"case variant":       `{"answers": {"P_goal": {"type": "noul", "noul": 0.1, "NOUL": 0.9}, "P_ac": {"type": "noul", "noul": 0.9}, "overall": {"type": "score", "score": 1}}}`,
		"case only":          `{"answers": {"P_goal": {"type": "noul", "Noul": 0.9}, "P_ac": {"type": "noul", "noul": 0.9}, "overall": {"type": "score", "score": 1}}}`,
		"answers case":       `{"Answers": {"P_goal": {"type": "noul", "noul": 0.9}}}`,
		"unknown top field":  `{"note": "x", "answers": {}}`,
		"unknown answer key": `{"answers": {"P_goal": {"type": "noul", "noul": 0.9, "yes": true}}}`,
		"wrong field type":   `{"answers": {"P_goal": {"type": "noul", "noul": "0.9"}}}`,
		"model not a string": `{"model": 1, "answers": {}}`,
		"answer not object":  `{"answers": {"P_goal": [1]}}`,
		"wrong shape":        `{"answers": [1]}`,
		"null answers":       `{"answers": null}`,
		"not an object":      `[1]`,
		"nested legend":      `{"answers": {"overall": {"type": "score", "score": 1, "legend": {"0": {"x": 1}}}}}`,
		"object confidence":  `{"answers": {"P_goal": {"type": "noul", "noul": 0.9, "confidence": {"x": 1}}}}`,
		"null confidence":    `{"answers": {"P_goal": {"type": "noul", "noul": 0.9, "confidence": null}}}`,
		"null legend":        `{"answers": {"overall": {"type": "score", "score": 1, "legend": null}}}`,
		"null probability":   `{"answers": {"overall": {"type": "score", "score": 1, "probabilities": {"0": null}}}}`,
		"null in an array":   `{"answers": {"overall": {"type": "score", "score": 1, "legend": {"0": [null]}}}}`,
		"null legend text":   `{"answers": {"overall": {"type": "score", "score": 1, "legend": {"0": null}}}}`,
	} {
		fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: body}}}
		_, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
		var providerErr *ProviderError
		if !errors.As(err, &providerErr) || providerErr.Class != ClassMalformed || providerErr.Message != "malformed reply" || strings.Contains(providerErr.Detail, "NOUL") || strings.Contains(providerErr.Detail, "note") {
			t.Fatalf("%s: err = %#v", name, err)
		}
	}
}

// Round 2 ruling 1: the real Gemini decisions reply (no model, a confidence
// and a legend beside each answer) and the real typesafe reply are read.
func TestProviderReadsBothRealReplyShapes(t *testing.T) {
	t.Parallel()
	gemini := `{"answers": {"P_goal": {"confidence": 0.93, "noul": 0.93, "type": "noul"}, "P_ac": {"confidence": 0.8, "noul": 0.8, "type": "noul"},
	  "overall": {"confidence": 0.6, "score": 1.8, "probabilities": {"0": 0.1, "1": 0.2, "2": 0.7}, "legend": {"0": "bad", "1": "ok", "2": "good"}, "type": "score"}},
	  "usage": {"total_tokens": 1237, "total_input_tokens": 1237, "input_tokens_by_modality": [{"modality": "text", "tokens": 1237}], "total_output_tokens": 0}}`
	fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: gemini}}}
	response, err := providerFor(t, wbconfig.DecisionProviderGemini, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	if err != nil || response.Snapshot != "" || *response.Answers["overall"].Score != 1.8 || validateAnswers(mustQuestions(t, testStandard), response.Answers) != nil {
		t.Fatalf("response = %+v, err = %v", response, err)
	}
}

// Ruling 4: an answer of the wrong type, a missing answer or an answer to a
// question that was not asked fails the voter.
func TestValidateAnswersRejectsWrongTypesAndUnaskedQuestions(t *testing.T) {
	t.Parallel()
	questions := mustQuestions(t, testStandard)
	p, score := 0.9, 2.0
	good := func() map[string]Answer {
		return map[string]Answer{"P_goal": {Type: TypeNoul, P: &p}, "P_ac": {Type: TypeNoul, P: &p}, "overall": {Type: TypeScore, Score: &score}}
	}
	if err := validateAnswers(questions, good()); err != nil {
		t.Fatal(err)
	}
	low, high := -0.5, 2.5
	set := func(key string, answer Answer) func(map[string]Answer) {
		return func(a map[string]Answer) { a[key] = answer }
	}
	cases := map[string]struct {
		mutate func(map[string]Answer)
		want   string
	}{
		"score typed noul":  {func(a map[string]Answer) { a["P_goal"] = Answer{Type: TypeScore, P: &p, Score: &score} }, "answer for P_goal has the wrong type"},
		"untyped":           {func(a map[string]Answer) { a["P_ac"] = Answer{P: &p} }, "answer for P_ac has the wrong type"},
		"noul with a score": {func(a map[string]Answer) { a["P_ac"] = Answer{Type: TypeNoul, P: &p, Score: &score} }, "answer for P_ac carries a score"},
		"score with a p":    {func(a map[string]Answer) { a["overall"] = Answer{Type: TypeScore, Score: &score, P: &p} }, "answer for overall carries a probability"},
		"missing":           {func(a map[string]Answer) { delete(a, "P_ac") }, "no answer for P_ac"},
		"extra":             {func(a map[string]Answer) { a["P_new"] = Answer{Type: TypeNoul, P: &p} }, "answer to a question that was not asked"},
		// Round 2 ruling 1: a score, probability or legend off the question's
		// three levels is refused.
		"score below range":              {func(a map[string]Answer) { a["overall"] = Answer{Type: TypeScore, Score: &low} }, "answer for overall has no score between 0 and 2"},
		"score above range":              {func(a map[string]Answer) { a["overall"] = Answer{Type: TypeScore, Score: &high} }, "answer for overall has no score between 0 and 2"},
		"unknown level":                  {set("overall", Answer{Type: TypeScore, Score: &score, Probabilities: map[string]float64{"3": 0.5}}), "answer for overall has level probabilities or legend text off its levels"},
		"padded level":                   {set("overall", Answer{Type: TypeScore, Score: &score, Probabilities: map[string]float64{"01": 0.5}}), "off its levels"},
		"level probability out of range": {set("overall", Answer{Type: TypeScore, Score: &score, Probabilities: map[string]float64{"1": 1.5}}), "off its levels"},
		"confidence out of range":        {func(a map[string]Answer) { a["P_goal"] = Answer{Type: TypeNoul, P: &p, Confidence: &high} }, "a confidence outside 0 to 1"},
		"legend on noul":                 {set("P_goal", Answer{Type: TypeNoul, P: &p, Legend: map[string]string{"0": "x"}}), "carries a score"},
		"unknown legend level":           {set("overall", Answer{Type: TypeScore, Score: &score, Legend: map[string]string{"7": "x"}}), "off its levels"},
		"empty legend text":              {set("overall", Answer{Type: TypeScore, Score: &score, Legend: map[string]string{"0": ""}}), "off its levels"},
	}
	for name, test := range cases {
		answers := good()
		test.mutate(answers)
		if err := validateAnswers(questions, answers); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: err = %v, want %q", name, err, test.want)
		}
	}
}

// Round 1 ruling 4 and round 2 rulings 1 and 9: Luna must answer exactly
// the questions sent, each with a reason, by the exact field names, and
// nothing else; a field that differs only in case is refused, and no error
// quotes what the model wrote.
func TestArbiterAnswersAreHeldToTheirSchema(t *testing.T) {
	t.Parallel()
	cases := testCases(t)
	if answers, err := parseArbiterAnswers([]byte(`{"answers": {"P_goal": {"yes": true, "why": "named"}}}`), cases); err != nil || answers["P_goal"].Why != "named" {
		t.Fatalf("answers = %+v, err = %v", answers, err)
	}
	for raw, want := range map[string]string{
		`{"answers": {"P_goal": {"yes": true}}}`:                                                "answer for P_goal: missing field",
		`{"answers": {"P_goal": {"yes": true, "why": "  "}}}`:                                   "answer for P_goal has no yes/no or no reasoning",
		`{"answers": {"P_goal": {"yes": true, "why": null}}}`:                                   "answer for P_goal has no yes/no or no reasoning",
		`{"answers": {"P_goal": {"yes": null, "why": "x"}}}`:                                    "answer for P_goal has no yes/no or no reasoning",
		`{"answers": {"P_goal": {"yes": "true", "why": "x"}}}`:                                  "answer for P_goal has no yes/no or no reasoning",
		`{"answers": {"P_goal": {"yes": false, "YES": true, "why": "x"}}}`:                      "answer for P_goal: unexpected field",
		`{"answers": {"P_goal": {"Yes": true, "why": "x"}}}`:                                    "answer for P_goal: unexpected field",
		`{"Answers": {"P_goal": {"yes": true, "why": "x"}}}`:                                    "answer: unexpected field",
		`{"answers": {"P_goal": {"yes": true, "why": "x", "confidence": 1}}}`:                   "answer for P_goal: unexpected field",
		`{"answers": {"P_goal": {"yes": true, "why": "x"}}, "note": "hi"}`:                      "answer: unexpected field",
		`{"answers": {"P_goal": {"yes": true, "why": "x"}, "P_ac": {"yes": true, "why": "x"}}}`: "not one answer per question sent",
		`{"answers": {"p_goal": {"yes": true, "why": "x"}}}`:                                    "no answer for P_goal",
		`{"answers": []}`:                                             "not one answer per question sent",
		`{"answers": {"P_goal": [true]}}`:                             "answer for P_goal: not a JSON object",
		`{"answers": {"P_goal": {"yes": true, "why": "x"}}} trailing`: "trailing data",
		`{"answers": {"P_goal": {"yes": false, "why": "a"}, "P_goal": {"yes": true, "why": "b"}}}`: "repeated key",
	} {
		_, err := parseArbiterAnswers([]byte(raw), cases)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "YES") || strings.Contains(err.Error(), "note") {
			t.Fatalf("%s: err = %v, want %q", raw, err, want)
		}
	}
}

// Round 1 ruling 5 and round 2 ruling 9: an error reply's message never
// reaches ordinary output; the private detail has the key redacted before it
// is cut, so no fragment of it survives.
func TestProviderKeepsAnErrorReplysMessagePrivateAndRedacted(t *testing.T) {
	t.Parallel()
	message := strings.Repeat("x", 190) + testKey
	fake := &fakeHTTP{replies: []fakeReply{{status: 401, body: `{"error": "` + message + `"}`}}}
	_, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Message != "HTTP 401" || strings.Contains(providerErr.Detail, testKey[:8]) || !strings.Contains(providerErr.Detail, "[redac") {
		t.Fatalf("err = %#v", err)
	}
}

// Round 2 ruling 1: a reply that redaction would change, the key anywhere
// in it or JSON-escaped in its model, is refused rather than redacted; a
// snapshot keeps no control character or newline and is bounded.
func TestProviderRefusesAReplyCarryingTheKeyAndCleansTheSnapshot(t *testing.T) {
	t.Parallel()
	escaped := ""
	for _, r := range testKey {
		escaped += fmt.Sprintf(`\u%04x`, r)
	}
	valid := `"answers": {"P_goal": {"type": "noul", "noul": 0.9}, "P_ac": {"type": "noul", "noul": 0.9}, "overall": {"type": "score", "score": 1}}`
	for name, body := range map[string]string{
		"raw key in an ignored field": `{"model": "m", ` + strings.Replace(valid, `"score": 1`, `"score": 1, "legend": {"0": "`+testKey+`"}`, 1) + `}`,
		"escaped key in the model":    `{"model": "` + escaped + `", ` + valid + `}`,
	} {
		fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: body}}}
		_, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
		var providerErr *ProviderError
		if !errors.As(err, &providerErr) || providerErr.Class != ClassMalformed || strings.Contains(providerErr.Detail, testKey) {
			t.Fatalf("%s: err = %#v", name, err)
		}
	}
	fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: `{"model": "jev\n1.14\u0007` + strings.Repeat("m", 300) + `", ` + valid + `}`}}}
	response, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	if err != nil || !strings.HasPrefix(response.Snapshot, "jev1.14mmm") || len(response.Snapshot) != maxSnapshotBytes+3 {
		t.Fatalf("snapshot = %q, err = %v", response.Snapshot, err)
	}
}

// Ruling 5: the production client refuses every redirect, so no provider
// header is ever replayed to another host.
func TestProductionClientRefusesRedirects(t *testing.T) {
	t.Parallel()
	client, ok := DefaultProviderDeps().HTTP.(*http.Client)
	if !ok || client.CheckRedirect == nil {
		t.Fatalf("client = %#v", DefaultProviderDeps().HTTP)
	}
	next := &http.Request{URL: &url.URL{Scheme: "https", Host: "elsewhere.example"}, Header: http.Header{"X-Goog-Api-Key": {testKey}}}
	if err := client.CheckRedirect(next, nil); err == nil || !strings.Contains(err.Error(), "redirect refused") || strings.Contains(err.Error(), testKey) {
		t.Fatalf("err = %v", err)
	}
}
