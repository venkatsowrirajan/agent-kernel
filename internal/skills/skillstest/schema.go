package skillstest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/google/jsonschema-go/jsonschema"
)

// ValidateJSON checks doc against a contract JSON Schema the way the pack
// contract says a pack checks it: doc is one JSON value with unique keys
// and every number an integer literal, and it matches schema.
func ValidateJSON(schema, doc []byte) error {
	if err := StrictJSON(doc); err != nil {
		return err
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(schema, &s); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		return err
	}
	return rs.Validate(v)
}

var integer = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// StrictJSON checks the contract's rules a JSON Schema can't state: doc is
// one JSON value, no object repeats a key, and every number is written as
// an integer, with no fraction or exponent.
func StrictJSON(doc []byte) error {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	if err := strictValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("text after the JSON value")
	}
	return nil
}

func strictValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Number:
		if !integer.MatchString(t.String()) {
			return fmt.Errorf("number %s isn't an integer literal", t)
		}
	case json.Delim:
		switch t {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				key := k.(string)
				if seen[key] {
					return fmt.Errorf("duplicate key %q", key)
				}
				seen[key] = true
				if err := strictValue(dec); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case '[':
			for dec.More() {
				if err := strictValue(dec); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
	}
	return nil
}
