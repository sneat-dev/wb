package briefcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
				return fmt.Errorf("repeated key %q", key)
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
