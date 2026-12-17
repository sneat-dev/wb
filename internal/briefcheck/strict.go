package briefcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// checkStrictJSON requires raw to be exactly one JSON value with no repeated
// object key at any depth. encoding/json alone accepts trailing data after a
// decoded value and lets a repeated key silently replace an earlier one, so a
// reply could carry two conflicting answers and be read as the later.
func checkStrictJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := walkJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	keys := map[string]bool{}
	for decoder.More() {
		if delim == '{' {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			// Inside an object every key token is a string.
			key, _ := keyToken.(string)
			if keys[key] {
				return errors.New("repeated key")
			}
			keys[key] = true
		}
		if err := walkJSONValue(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

// objectFields decodes raw as one JSON object whose keys are all in required
// or optional, compared exactly, case included, with every required key
// present. encoding/json matches struct fields case-insensitively, so a
// reply carrying both "yes" and "YES" would be read as whichever came last;
// decoding into a map and naming every field keeps the schema exact. Errors
// are fixed text: a key is provider-supplied and never echoed.
func objectFields(raw json.RawMessage, required, optional []string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, errors.New("not a JSON object")
	}
	allowed := map[string]bool{}
	for _, name := range append(append([]string{}, required...), optional...) {
		allowed[name] = true
	}
	for name := range fields {
		if !allowed[name] {
			return nil, errors.New("unexpected field")
		}
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return nil, errors.New("missing field")
		}
	}
	return fields, nil
}
