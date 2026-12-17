// Package briefcheck asks several decision models, in parallel, a set of typed
// questions about an agent task brief, reduces their answers to a consensus
// verdict (READY, FIX or an error), asks an arbiter to settle disputed
// questions, and records every check for later analysis
// (spec/features/brief-check).
//
// It never reports READY on a failure: too few providers answering is an
// error, not a verdict.
package briefcheck

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Question types. A noul question is answered with a probability that the
// answer is yes; a score question with a number on its criteria scale.
const (
	TypeNoul  = "noul"
	TypeScore = "score"
)

// Question is one named question from the standard.
type Question struct {
	Key          string
	Type         string
	Instructions string
	// WhenTrue and WhenFalse are a noul question's optional criteria.true and
	// criteria.false.
	WhenTrue  string
	WhenFalse string
	// Levels are a score question's criteria, lowest first.
	Levels []string
	// Version is the sha256 of the question's compact JSON definition, so a
	// rewritten question is a new version in the stats.
	Version string
	// fields is the definition as written, sent verbatim where a provider
	// accepts it.
	fields map[string]json.RawMessage
}

// Questions is the parsed standard, in the file's key order.
type Questions struct {
	List []Question
}

// Noul returns the yes/no questions in order.
func (questions Questions) Noul() []Question {
	var noul []Question
	for _, question := range questions.List {
		if question.Type == TypeNoul {
			noul = append(noul, question)
		}
	}
	return noul
}

// ParseQuestions reads a standard: a JSON object mapping each question key to
// {type, instructions, criteria?}. A noul question's criteria is an optional
// {"true": ..., "false": ...}; a score question's is a list of at least two
// levels. At least one noul question is required, because the verdict is
// decided by noul questions alone.
func ParseQuestions(raw []byte) (Questions, error) {
	if err := checkStrictJSON(raw); err != nil {
		return Questions{}, fmt.Errorf("parse the standard: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return Questions{}, errors.New("the standard must be a JSON object of named questions")
	}
	var questions Questions
	seen := map[string]bool{}
	for decoder.More() {
		// checkStrictJSON proved the document is one valid object, so its
		// key and value tokens decode without error; inside an object every
		// key token is a string.
		token, _ := decoder.Token()
		key, _ := token.(string)
		var definition json.RawMessage
		_ = decoder.Decode(&definition)
		if strings.TrimSpace(key) == "" || seen[key] {
			return Questions{}, fmt.Errorf("question key %q is empty or repeated", key)
		}
		seen[key] = true
		question, err := parseQuestion(key, definition)
		if err != nil {
			return Questions{}, err
		}
		questions.List = append(questions.List, question)
	}
	if len(questions.Noul()) == 0 {
		return Questions{}, errors.New("the standard has no noul (yes/no) question, so no verdict could be reached")
	}
	return questions, nil
}

func parseQuestion(key string, definition json.RawMessage) (Question, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(definition, &fields); err != nil || fields == nil {
		return Question{}, fmt.Errorf("question %q must be a JSON object", key)
	}
	var shape struct {
		Type         string `json:"type"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(definition, &shape); err != nil {
		return Question{}, fmt.Errorf("question %q: %w", key, err)
	}
	if strings.TrimSpace(shape.Instructions) == "" {
		return Question{}, fmt.Errorf("question %q has no instructions", key)
	}
	var compact bytes.Buffer
	// definition decoded as an object above, so it is valid JSON.
	_ = json.Compact(&compact, definition)
	sum := sha256.Sum256(compact.Bytes())
	question := Question{Key: key, Type: shape.Type, Instructions: shape.Instructions, Version: hex.EncodeToString(sum[:]), fields: fields}
	criteria, hasCriteria := fields["criteria"]
	switch shape.Type {
	case TypeNoul:
		if hasCriteria {
			var when map[string]string
			if err := json.Unmarshal(criteria, &when); err != nil || when == nil {
				return Question{}, fmt.Errorf("noul question %q: criteria must be {\"true\": ..., \"false\": ...}", key)
			}
			for name := range when {
				if name != "true" && name != "false" {
					return Question{}, fmt.Errorf("noul question %q: criteria has unknown key %q; use true and false", key, name)
				}
				if strings.TrimSpace(when[name]) == "" {
					return Question{}, fmt.Errorf("noul question %q: criteria %q is empty", key, name)
				}
			}
			question.WhenTrue, question.WhenFalse = when["true"], when["false"]
		}
	case TypeScore:
		if err := json.Unmarshal(criteria, &question.Levels); err != nil || len(question.Levels) < 2 {
			return Question{}, fmt.Errorf("score question %q needs criteria: a list of at least two levels", key)
		}
		for _, level := range question.Levels {
			if strings.TrimSpace(level) == "" {
				return Question{}, fmt.Errorf("score question %q has an empty level", key)
			}
		}
	default:
		return Question{}, fmt.Errorf("question %q has unsupported type %q; use noul or score", key, shape.Type)
	}
	return question, nil
}

// requestQuestions renders the questions object for a provider, in the
// standard's key order. With foldCriteria, a noul question's criteria are
// moved into its instructions (for a provider that rejects them there).
func requestQuestions(questions Questions, foldCriteria bool) json.RawMessage {
	var body bytes.Buffer
	body.WriteByte('{')
	for index, question := range questions.List {
		if index > 0 {
			body.WriteByte(',')
		}
		// Strings, raw messages from a valid document: encoding cannot fail.
		key, _ := json.Marshal(question.Key)
		body.Write(key)
		body.WriteByte(':')
		fields := question.fields
		if foldCriteria && question.Type == TypeNoul {
			if _, ok := fields["criteria"]; ok {
				fields = foldedFields(question)
			}
		}
		body.Write(orderedObject(fields))
	}
	body.WriteByte('}')
	return body.Bytes()
}

// foldedFields returns a noul question's definition with its criteria folded
// into the instructions.
func foldedFields(question Question) map[string]json.RawMessage {
	fields := map[string]json.RawMessage{}
	for name, value := range question.fields {
		if name != "criteria" {
			fields[name] = value
		}
	}
	instructions := question.Instructions
	if question.WhenTrue != "" {
		instructions += "\nAnswer yes when: " + question.WhenTrue
	}
	if question.WhenFalse != "" {
		instructions += "\nAnswer no when: " + question.WhenFalse
	}
	fields["instructions"], _ = json.Marshal(instructions)
	return fields
}

// orderedObject encodes fields with type and instructions first and the rest
// sorted, so request bodies are deterministic.
func orderedObject(fields map[string]json.RawMessage) []byte {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	rank := func(name string) string {
		switch name {
		case "type":
			return "0"
		case "instructions":
			return "1"
		}
		return "2" + name
	}
	sort.Slice(names, func(i, j int) bool { return rank(names[i]) < rank(names[j]) })
	var object bytes.Buffer
	object.WriteByte('{')
	for index, name := range names {
		if index > 0 {
			object.WriteByte(',')
		}
		key, _ := json.Marshal(name)
		object.Write(key)
		object.WriteByte(':')
		var compact bytes.Buffer
		_ = json.Compact(&compact, fields[name])
		object.Write(compact.Bytes())
	}
	object.WriteByte('}')
	return object.Bytes()
}
