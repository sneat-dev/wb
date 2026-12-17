package briefcheck

import (
	"context"
	"errors"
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
		`{"a": 1, "a": 2}`:        `repeated key "a"`,
		`{"x": {"a": 1, "a": 1}}`: `repeated key "a"`,
		`[{"a": 1, "a": 2}]`:      `repeated key "a"`,
		`{1: 2}`:                  "member name must be a string",
		`{"a": 1`:                 "unexpected end",
		``:                        "EOF",
	}
	for raw, want := range cases {
		if err := checkStrictJSON([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: err = %v, want %q", raw, err, want)
		}
	}
}

// Ruling 4: a reply with data after its JSON body fails the voter.
func TestProviderRejectsTrailingDataAndRepeatedKeys(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"trailing":    goodReply + ` {"answers": {}}`,
		"repeated":    `{"answers": {"P_goal": {"type": "noul", "noul": 0.1, "noul": 0.9}}}`,
		"wrong shape": `{"answers": [1]}`,
	} {
		fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: body}}}
		_, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
		var providerErr *ProviderError
		if !errors.As(err, &providerErr) || providerErr.Class != ClassMalformed {
			t.Fatalf("%s: err = %v", name, err)
		}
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
	cases := map[string]struct {
		mutate func(map[string]Answer)
		want   string
	}{
		"score typed noul":  {func(a map[string]Answer) { a["P_goal"] = Answer{Type: TypeScore, P: &p, Score: &score} }, `answer for P_goal has type "score", not "noul"`},
		"untyped":           {func(a map[string]Answer) { a["P_ac"] = Answer{P: &p} }, `answer for P_ac has type "", not "noul"`},
		"noul with a score": {func(a map[string]Answer) { a["P_ac"] = Answer{Type: TypeNoul, P: &p, Score: &score} }, "answer for P_ac carries a score"},
		"score with a p":    {func(a map[string]Answer) { a["overall"] = Answer{Type: TypeScore, Score: &score, P: &p} }, "answer for overall carries a probability"},
		"missing":           {func(a map[string]Answer) { delete(a, "P_ac") }, "no answer for P_ac"},
		"extra":             {func(a map[string]Answer) { a["P_new"] = Answer{Type: TypeNoul, P: &p} }, `answer for a question that was not asked: "P_new"`},
	}
	for name, test := range cases {
		answers := good()
		test.mutate(answers)
		if err := validateAnswers(questions, answers); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: err = %v, want %q", name, err, test.want)
		}
	}
}

// Ruling 4: Luna must answer exactly the questions sent, each with a reason,
// and nothing else.
func TestArbiterAnswersAreHeldToTheirSchema(t *testing.T) {
	t.Parallel()
	cases := testCases(t)
	if answers, err := parseArbiterAnswers([]byte(`{"answers": {"P_goal": {"yes": true, "why": "named"}}}`), cases); err != nil || answers["P_goal"].Why != "named" {
		t.Fatalf("answers = %+v, err = %v", answers, err)
	}
	for raw, want := range map[string]string{
		`{"answers": {"P_goal": {"yes": true}}}`:                                                   "no reasoning for P_goal",
		`{"answers": {"P_goal": {"yes": true, "why": "  "}}}`:                                      "no reasoning for P_goal",
		`{"answers": {"P_goal": {"yes": true, "why": null}}}`:                                      "no reasoning for P_goal",
		`{"answers": {"P_goal": {"yes": true, "why": "x", "confidence": 1}}}`:                      "unknown field",
		`{"answers": {"P_goal": {"yes": true, "why": "x"}}, "note": "hi"}`:                         "unknown field",
		`{"answers": {"P_goal": {"yes": true, "why": "x"}, "P_ac": {"yes": true, "why": "x"}}}`:    `answer to a question it was not sent: "P_ac"`,
		`{"answers": {"P_goal": {"yes": true, "why": "x"}}} trailing`:                              "trailing data",
		`{"answers": {"P_goal": {"yes": false, "why": "a"}, "P_goal": {"yes": true, "why": "b"}}}`: `repeated key "P_goal"`,
	} {
		if _, err := parseArbiterAnswers([]byte(raw), cases); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: err = %v, want %q", raw, err, want)
		}
	}
}

// Ruling 5: the key is redacted before an error message is truncated, so no
// fragment of it survives the cut.
func TestProviderRedactsTheKeyBeforeTruncatingItsMessage(t *testing.T) {
	t.Parallel()
	message := strings.Repeat("x", 190) + testKey
	fake := &fakeHTTP{replies: []fakeReply{{status: 401, body: `{"error": "` + message + `"}`}}}
	_, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	if err == nil || strings.Contains(err.Error(), testKey[:8]) || !strings.Contains(err.Error(), "[redac") {
		t.Fatalf("err = %v", err)
	}
}

// Ruling 5: every provider-returned string kept in output or the store is
// redacted: the model snapshot, answer types and keys, and score levels.
func TestProviderRedactsTheKeyFromEveryReturnedString(t *testing.T) {
	t.Parallel()
	body := `{"model": "` + testKey + strings.Repeat("m", 300) + `", "answers": {
	  "P_goal": {"type": "noul` + testKey + `", "noul": 0.9},
	  "` + testKey + `": {"type": "noul", "noul": 0.9},
	  "overall": {"type": "score", "score": 1, "probabilities": {"` + testKey + `": 1}}}}`
	fake := &fakeHTTP{replies: []fakeReply{{status: 200, body: body}}}
	response, err := providerFor(t, wbconfig.DecisionProviderTypesafe, fake, keyEnv()).Ask(context.Background(), "b", mustQuestions(t, testStandard))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(response.Snapshot, testKey) || !strings.HasPrefix(response.Snapshot, "[redacted]") || len(response.Snapshot) > maxSnapshotBytes+3 {
		t.Fatalf("snapshot = %q", response.Snapshot)
	}
	if response.Answers["P_goal"].Type != "noul[redacted]" || response.Answers["overall"].Probabilities["[redacted]"] != 1 {
		t.Fatalf("answers = %+v", response.Answers)
	}
	if _, ok := response.Answers["[redacted]"]; !ok {
		t.Fatalf("answer keys = %+v", response.Answers)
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
