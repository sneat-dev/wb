package briefcheck

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const testStandard = `{
 "P_goal": {"type": "noul", "instructions": "Is the goal concrete?",
            "criteria": {"true": "symptom and target named", "false": "only an issue number"}},
 "P_ac": {"type": "noul", "instructions": "Are the criteria testable?"},
 "overall": {"type": "score", "instructions": "How ready?", "criteria": ["bad", "ok", "good"]}
}`

func mustQuestions(t *testing.T, raw string) Questions {
	t.Helper()
	questions, err := ParseQuestions([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return questions
}

func TestParseQuestionsKeepsFileOrderTypesAndCriteria(t *testing.T) {
	t.Parallel()
	questions := mustQuestions(t, testStandard)
	var keys []string
	for _, question := range questions.List {
		keys = append(keys, question.Key)
	}
	if !reflect.DeepEqual(keys, []string{"P_goal", "P_ac", "overall"}) {
		t.Fatalf("keys = %v", keys)
	}
	goal := questions.List[0]
	if goal.Type != TypeNoul || goal.WhenTrue != "symptom and target named" || goal.WhenFalse != "only an issue number" || len(goal.Version) != 64 {
		t.Fatalf("goal = %#v", goal)
	}
	if overall := questions.List[2]; !reflect.DeepEqual(overall.Levels, []string{"bad", "ok", "good"}) {
		t.Fatalf("levels = %v", overall.Levels)
	}
	if noul := questions.Noul(); len(noul) != 2 || noul[1].Key != "P_ac" {
		t.Fatalf("noul = %v", noul)
	}
}

func TestQuestionVersionChangesOnlyWhenTheDefinitionChanges(t *testing.T) {
	t.Parallel()
	compact := mustQuestions(t, `{"a":{"type":"noul","instructions":"Is it?"}}`).List[0].Version
	spaced := mustQuestions(t, "{ \"a\" : { \"type\" : \"noul\", \"instructions\" : \"Is it?\" } }").List[0].Version
	reworded := mustQuestions(t, `{"a":{"type":"noul","instructions":"Is it really?"}}`).List[0].Version
	if compact != spaced || compact == reworded {
		t.Fatalf("versions compact=%s spaced=%s reworded=%s", compact, spaced, reworded)
	}
}

func TestParseQuestionsRejectsMalformedStandards(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ raw, want string }{
		"not an object":     {`["a"]`, "must be a JSON object of named questions"},
		"empty":             {``, "parse the standard: EOF"},
		"bad key":           {`{1: 2}`, "parse the standard"},
		"bad value":         {`{"a": }`, "parse the standard"},
		"empty key":         {`{" ": {"type": "noul", "instructions": "x"}}`, "empty or repeated"},
		"repeated key":      {`{"a": {"type": "noul", "instructions": "x"}, "a": {"type": "noul", "instructions": "y"}}`, `repeated key "a"`},
		"question not obj":  {`{"a": 1}`, `question "a" must be a JSON object`},
		"question null":     {`{"a": null}`, `question "a" must be a JSON object`},
		"wrong field type":  {`{"a": {"type": 1, "instructions": "x"}}`, `question "a"`},
		"no instructions":   {`{"a": {"type": "noul"}}`, "has no instructions"},
		"noul criteria":     {`{"a": {"type": "noul", "instructions": "x", "criteria": ["y"]}}`, `criteria must be {"true"`},
		"noul criteria key": {`{"a": {"type": "noul", "instructions": "x", "criteria": {"yes": "y"}}}`, `unknown key "yes"`},
		"score criteria":    {`{"a": {"type": "noul", "instructions": "x"}, "s": {"type": "score", "instructions": "x", "criteria": ["one"]}}`, "at least two levels"},
		"score no criteria": {`{"a": {"type": "noul", "instructions": "x"}, "s": {"type": "score", "instructions": "x"}}`, "at least two levels"},
		"type":              {`{"a": {"type": "rank", "instructions": "x"}}`, `unsupported type "rank"`},
		"unterminated":      {`{"a": {"type": "noul", "instructions": "x"}`, "parse the standard"},
		"mismatched close":  {`{"a": {"type": "noul", "instructions": "x"}]`, "parse the standard"},
		"trailing data":     {`{"a": {"type": "noul", "instructions": "x"}} {}`, "trailing data"},
		"extra close":       {`{"a": {"type": "noul", "instructions": "x"}}}`, "trailing data"},
		"null criteria":     {`{"a": {"type": "noul", "instructions": "x", "criteria": null}}`, `criteria must be {"true"`},
		"empty criterion":   {`{"a": {"type": "noul", "instructions": "x", "criteria": {"true": " "}}}`, `criteria "true" is empty`},
		"empty level":       {`{"a": {"type": "noul", "instructions": "x"}, "s": {"type": "score", "instructions": "x", "criteria": ["one", ""]}}`, "has an empty level"},
		"nested repeat":     {`{"a": {"type": "noul", "type": "score", "instructions": "x"}}`, `repeated key "type"`},
		"no noul":           {`{"s": {"type": "score", "instructions": "x", "criteria": ["a", "b"]}}`, "no noul"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseQuestions([]byte(test.raw)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRequestQuestionsSendsDefinitionsNativelyOrFolded(t *testing.T) {
	t.Parallel()
	questions := mustQuestions(t, `{
	  "both": {"criteria": {"true": "T", "false": "F"}, "instructions": "Q?", "type": "noul", "weight": 2},
	  "yesonly": {"type": "noul", "instructions": "Y?", "criteria": {"true": "T"}},
	  "noonly": {"type": "noul", "instructions": "N?", "criteria": {"false": "F"}},
	  "plain": {"type": "noul", "instructions": "P?"},
	  "s": {"type": "score", "instructions": "S?", "criteria": ["a", "b"]}
	}`)
	native := string(requestQuestions(questions, false))
	wantNative := `{"both":{"type":"noul","instructions":"Q?","criteria":{"true":"T","false":"F"},"weight":2},` +
		`"yesonly":{"type":"noul","instructions":"Y?","criteria":{"true":"T"}},` +
		`"noonly":{"type":"noul","instructions":"N?","criteria":{"false":"F"}},` +
		`"plain":{"type":"noul","instructions":"P?"},` +
		`"s":{"type":"score","instructions":"S?","criteria":["a","b"]}}`
	if native != wantNative {
		t.Fatalf("native =\n%s\nwant\n%s", native, wantNative)
	}
	var folded map[string]map[string]any
	if err := json.Unmarshal(requestQuestions(questions, true), &folded); err != nil {
		t.Fatal(err)
	}
	if _, ok := folded["both"]["criteria"]; ok || folded["both"]["instructions"] != "Q?\nAnswer yes when: T\nAnswer no when: F" || folded["both"]["weight"] != 2.0 {
		t.Fatalf("folded both = %#v", folded["both"])
	}
	if folded["yesonly"]["instructions"] != "Y?\nAnswer yes when: T" || folded["noonly"]["instructions"] != "N?\nAnswer no when: F" {
		t.Fatalf("folded partial = %#v %#v", folded["yesonly"], folded["noonly"])
	}
	if folded["plain"]["instructions"] != "P?" || folded["s"]["criteria"] == nil {
		t.Fatalf("unfolded = %#v %#v", folded["plain"], folded["s"])
	}
}
