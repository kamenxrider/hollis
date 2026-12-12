// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kamenxrider/hollis/internal/jsonoutput"
)

// JSONValidation is a local, immutable postcondition. Neither document is
// passed to a model. A schema checks structure, an expectation checks values.
type JSONValidation struct {
	schema   *Schema
	expected *schemaValue
}

// JSONFailure describes the first failed check. Pointer is a JSON pointer
// rooted at the contract, or the empty string for a document-level failure.
// It never includes a key learned from model output.
type JSONFailure struct {
	Stage   string `json:"stage"`
	Reason  string `json:"reason"`
	Pointer string `json:"pointer"`
}

func (f *JSONFailure) Error() string {
	where := ""
	if f.Pointer != "" {
		where = " at " + sanitizeSchemaPointer(f.Pointer)
	}
	return "JSON " + f.Stage + " validation failed" + where + " (" +
		strings.ReplaceAll(f.Reason, "_", " ") + "). No retry was attempted."
}

// NewJSONValidation preflights both contracts before inference. Nil means
// absent. A supplied empty file, even if the other contract is valid, fails.
func NewJSONValidation(schema, expected []byte) (*JSONValidation, error) {
	if schema == nil && expected == nil {
		return nil, nil
	}
	v := &JSONValidation{}
	if schema != nil {
		if err := checkContract("Validation schema", schema); err != nil {
			return nil, err
		}
		parsed, err := ParseSchema(schema)
		if err != nil {
			// A parser pointer may include arbitrary caller-supplied names.
			return nil, errors.New("validation schema must use the supported object schema subset with unique keys")
		}
		v.schema = parsed
	}
	if expected != nil {
		if err := checkContract("Expected JSON", expected); err != nil {
			return nil, err
		}
		value, failure := decodeValidationObject(expected)
		if failure != nil {
			return nil, errors.New("expected JSON must be one object with unique keys")
		}
		if v.checkSchema(value) != nil {
			return nil, errors.New("expected JSON does not satisfy the validation schema")
		}
		v.expected = &value
	}
	return v, nil
}

func checkContract(name string, data []byte) error {
	if len(data) > SchemaMaxBytes {
		return errors.New(name + " exceeds 64 KiB")
	}
	if !json.Valid(data) {
		return errors.New(name + " must be valid JSON")
	}
	if reason := checkJSONEncoding(data); reason != "" {
		return errors.New(name + " has invalid Unicode or excessive nesting")
	}
	return nil
}

// Check applies the ordinary one-object framing rules first. It returns
// exactly the cleaned output, or no output at all on failure.
func (v *JSONValidation) Check(text string) (string, *JSONFailure) {
	clean, ok := jsonoutput.Object(text)
	if !ok {
		return "", &JSONFailure{Stage: "syntax", Reason: "invalid_object"}
	}
	if v == nil {
		return clean, nil
	}
	data := []byte(clean)
	if reason := checkJSONEncoding(data); reason != "" {
		return "", &JSONFailure{Stage: "syntax", Reason: reason}
	}
	actual, failure := decodeValidationObject(data)
	if failure != nil {
		return "", failure
	}
	if failure := v.checkSchema(actual); failure != nil {
		return "", failure
	}
	if v.expected != nil {
		if failure := compareJSON(actual, *v.expected, ""); failure != nil {
			return "", failure
		}
	}
	return clean, nil
}

// Both callers have checked the framing and encoding. The token reader
// rejects duplicate keys after unescaping them and retains number literals.
func decodeValidationObject(data []byte) (schemaValue, *JSONFailure) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeJSONValue(decoder, "", "", true)
	if err != nil || value.kind != schemaObject {
		reason := "invalid_object"
		if errors.Is(err, errDuplicateObjectKey) {
			reason = "duplicate_key"
		}
		return schemaValue{}, &JSONFailure{Stage: "syntax", Reason: reason}
	}
	return value, nil
}

// checkJSONEncoding runs on syntactically valid JSON. Bound recursion before
// building a tree and reject encodings that encoding/json would silently turn
// into the replacement character. An escaped backslash quotes the next byte,
// so a literal "\\uD800" must not be interpreted as a surrogate.
func checkJSONEncoding(data []byte) string {
	if !utf8.Valid(data) {
		return "invalid_unicode"
	}
	depth, quoted := 0, false
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '"':
			quoted = !quoted
		case '\\':
			i++
			if data[i] != 'u' {
				continue
			}
			code, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
			i += 4
			if code < 0xd800 || code > 0xdfff {
				continue
			}
			if code >= 0xdc00 || i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return "invalid_unicode"
			}
			low, _ := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return "invalid_unicode"
			}
			i += 6
		case '{', '[':
			if !quoted {
				depth++
				if depth > 64 {
					return "too_deep"
				}
			}
		case '}', ']':
			if !quoted {
				depth--
			}
		}
	}
	return ""
}

func (v *JSONValidation) checkSchema(value schemaValue) *JSONFailure {
	if v.schema == nil {
		return nil
	}
	fault := checkSchemaValue(value, v.schema.root, "")
	if fault.pointer == "" {
		return nil
	}
	reason := map[string]string{
		"has the wrong type":                       "wrong_type",
		"contains a property that is not declared": "unexpected_key",
		"is required and missing":                  "missing_key",
		"has too few items":                        "too_few_items",
		"has too many items":                       "too_many_items",
		"is not one of the allowed values":         "enum_mismatch",
		"is outside the allowed range":             "out_of_range",
	}[fault.reason]
	if reason == "" {
		reason = "schema_mismatch"
	}
	// The native evaluator uses "/" for the root and fault.pointer can name
	// an undeclared model-supplied key. Only fault.at is safe to return.
	at := fault.at
	if at == "/" {
		at = ""
	}
	return validationFailure("schema", reason, at)
}

const maxValidationPointer = 256

func validationFailure(stage, reason, path string) *JSONFailure {
	if len(path) > maxValidationPointer || !printableASCII(path) {
		path = ""
	}
	return &JSONFailure{Stage: stage, Reason: reason, Pointer: path}
}

// Only expected keys and array indices may contribute to a failure pointer.
// Traversing sorted keys keeps the first reported difference deterministic.
func compareJSON(actual, expected schemaValue, path string) *JSONFailure {
	// Once the pointer is too long to report, retain only the overflow mark
	// instead of copying the entire prefix into every descendant's path.
	if len(path) > maxValidationPointer {
		path = path[:maxValidationPointer+1]
	}
	if actual.kind != expected.kind {
		return validationFailure("content", "wrong_type", path)
	}
	switch expected.kind {
	case schemaObject:
		for _, key := range sortedKeys(expected.object) {
			child, ok := actual.object[key]
			if !ok {
				return validationFailure("content", "missing_key", pointer(path, key))
			}
			if failure := compareJSON(child, expected.object[key], pointer(path, key)); failure != nil {
				return failure
			}
		}
		if len(actual.object) != len(expected.object) {
			return validationFailure("content", "unexpected_key", path)
		}
	case schemaArray:
		if len(actual.array) != len(expected.array) {
			return validationFailure("content", "array_length", path)
		}
		for i, child := range expected.array {
			if failure := compareJSON(actual.array[i], child, path+"/"+strconv.Itoa(i)); failure != nil {
				return failure
			}
		}
	default:
		if actual.text != expected.text || actual.number != expected.number || actual.boolean != expected.boolean {
			return validationFailure("content", "value_mismatch", path)
		}
	}
	return nil
}
