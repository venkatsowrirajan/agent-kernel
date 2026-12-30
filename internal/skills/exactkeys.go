package skills

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// exactKeys checks raw against the struct type v decodes into, at every
// level the kernel reads: each object key that names a field, ignoring
// case, must name it exactly and only once. encoding/json would match
// "Guard" to guard and keep the last of two keys, so a pack's checker,
// which reads keys exactly, would judge a registry the kernel reads
// differently. Keys that name no field are left alone, and a value of
// the wrong JSON type is left for json.Unmarshal to refuse.
func exactKeys(raw []byte, t reflect.Type) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || t == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		return exactKeys(raw, t.Elem())
	case reflect.Slice:
		var items []json.RawMessage
		if raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
			return nil
		}
		for i, item := range items {
			if err := exactKeys(item, t.Elem()); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
	case reflect.Map:
		var m map[string]json.RawMessage
		if raw[0] != '{' || json.Unmarshal(raw, &m) != nil {
			return nil
		}
		for k, v := range m {
			if err := exactKeys(v, t.Elem()); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	case reflect.Struct:
		return exactObject(raw, t)
	}
	return nil
}

func exactObject(raw []byte, t reflect.Type) error {
	if raw[0] != '{' {
		return nil
	}
	fields := map[string]reflect.Type{}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.IsExported() && name != "" && name != "-" {
			fields[name] = f.Type
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil { // {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil
		}
		key := tok.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil
		}
		for name, ft := range fields {
			if !strings.EqualFold(key, name) {
				continue
			}
			switch {
			case key != name:
				return fmt.Errorf("key %q must be spelled %q", key, name)
			case seen[name]:
				return fmt.Errorf("key %q appears twice", name)
			}
			seen[name] = true
			if err := exactKeys(v, ft); err != nil {
				return fmt.Errorf("%s%w", keyPath(name, err), err)
			}
		}
	}
	return nil
}

// keyPath is how a nested error names the key it sits under: "skills" before
// "[0]: ...", "skills: " before anything else.
func keyPath(name string, err error) string {
	if strings.HasPrefix(err.Error(), "[") {
		return name
	}
	return name + ": "
}
