// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import (
	"encoding/json"
	"strings"
	"testing"
)

const countContract = `{
  "type":"object", "additionalProperties":false,
  "properties":{"count":{"type":"integer","minimum":0,"maximum":10}},
  "required":["count"]
}`

func TestJSONValidationPreflight(t *testing.T) {
	if v, err := NewJSONValidation(nil, nil); v != nil || err != nil {
		t.Fatalf("absent contracts: %v, %v", v, err)
	}
	for _, doc := range []string{
		"", " \t\n", `{"private-key":`, `null`, `[]`, `"private-value"`, `{} {}`,
		`{"private-key":1,"private-\u006bey":2}`,
		`{"type":"object","default":[{"private-key":1,"private-key":2}]}`,
		`{"type":"object","description":"\ud800"}`,
		`{"type":"object","description":"` + "\xff" + `"}`,
		`{"type":"object","default":` + strings.Repeat("[", 64) + "0" + strings.Repeat("]", 64) + "}",
		countContract + strings.Repeat(" ", SchemaMaxBytes-len(countContract)+1),
	} {
		checkRejectedContract(t, []byte(doc), nil)
		checkRejectedContract(t, nil, []byte(doc))
	}
	checkRejectedContract(t, []byte(`{"type":"object","private-key":"private-value"}`), nil)
	checkRejectedContract(t, []byte(`{"type":"object","additionalProperties":true}`), nil)
	for _, doc := range []string{`{}`, `{"count":"private-value"}`, `{"count":11}`, `{"count":7,"private-key":7}`} {
		checkRejectedContract(t, []byte(countContract), []byte(doc))
	}
	checkRejectedContract(t, []byte(countContract), []byte{})
	checkRejectedContract(t, []byte{}, []byte(`{}`))
	expected := `{"count":7}`
	schema := countContract + strings.Repeat(" ", SchemaMaxBytes-len(countContract))
	if _, err := NewJSONValidation([]byte(schema), []byte(expected+strings.Repeat(" ", SchemaMaxBytes-len(expected)))); err != nil {
		t.Fatalf("64 KiB contracts: %v", err)
	}
}

func checkRejectedContract(t *testing.T, schema, expected []byte) {
	t.Helper()
	v, err := NewJSONValidation(schema, expected)
	if err == nil || v != nil {
		t.Fatalf("invalid contract accepted (schema bytes %d, expected bytes %d)", len(schema), len(expected))
	}
	if strings.Contains(err.Error(), "private-") {
		t.Fatalf("caller input leaked in preflight error: %v", err)
	}
}

func TestJSONValidationScoring(t *testing.T) {
	v, err := NewJSONValidation([]byte(countContract), []byte(`{"count":7}`))
	if err != nil {
		t.Fatal(err)
	}
	const clean = `{ "count" : 7 }`
	got, failure := v.Check(" \n```json\r\n" + clean + "\n```\t")
	if failure != nil || got != clean {
		t.Fatalf("accepted answer changed: %q, %v", got, failure)
	}
	for _, tc := range []struct{ answer, stage, reason, pointer string }{
		{`{"count":7} trailing`, "syntax", "invalid_object", ""},
		{`[]`, "syntax", "invalid_object", ""},
		{`{"count":7,"co\u0075nt":"private-value"}`, "syntax", "duplicate_key", ""},
		{`{"private-key":[{"x":1,"x":1}]}`, "syntax", "duplicate_key", ""},
		{`{}`, "schema", "missing_key", "/count"},
		{`{"count":7,"private-key":"private-value"}`, "schema", "unexpected_key", ""},
		{`{"count":"7"}`, "schema", "wrong_type", "/count"},
		{`{"count":7.1}`, "schema", "wrong_type", "/count"},
		{`{"count":11}`, "schema", "out_of_range", "/count"},
		{`{"count":8}`, "content", "value_mismatch", "/count"},
		{`{"count":7.0}`, "content", "value_mismatch", "/count"},
		{`{"count":7e0}`, "content", "value_mismatch", "/count"},
	} {
		checkJSONFailure(t, v, tc.answer, tc.stage, tc.reason, tc.pointer)
	}
}

func checkJSONFailure(t *testing.T, v *JSONValidation, answer, stage, reason, path string) {
	t.Helper()
	got, failure := v.Check(answer)
	if got != "" || failure == nil || *failure != (JSONFailure{Stage: stage, Reason: reason, Pointer: path}) {
		t.Fatalf("got %q, %+v, want no output and %s/%s at %q", got, failure, stage, reason, path)
	}
	data, err := json.Marshal(failure)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data)+failure.Error(), "private-") || strings.ContainsAny(failure.Error(), "\n\x1b") {
		t.Fatalf("unsafe failure: %s, %v", data, failure)
	}
}

func TestJSONValidationExpectedOnly(t *testing.T) {
	const document = `{"a/b~":[null,false,{"label":"private-expected"}],"n":9007199254740993,"other":1e999}`
	v, err := NewJSONValidation(nil, []byte(document))
	if err != nil {
		t.Fatal(err)
	}
	const reordered = `{"other":1e999, "n":9007199254740993, "a\/b~":[null,false,{"label":"private-\u0065xpected"}]}`
	if got, failure := v.Check(reordered); got != reordered || failure != nil {
		t.Fatalf("object order, escaping or precision changed: %q, %v", got, failure)
	}
	const field = "/a~1b~0"
	for _, tc := range []struct{ old, replacement, reason, pointer string }{
		{"9007199254740993", "9007199254740992", "value_mismatch", "/n"},
		{"1e999", "1E999", "value_mismatch", "/other"},
		{"null,false", "false,null", "wrong_type", field + "/0"},
		{"null", `"null"`, "wrong_type", field + "/0"},
		{"false", "true", "value_mismatch", field + "/1"},
		{"false,", "", "array_length", field},
		{"private-expected", "private-actual", "value_mismatch", field + "/2/label"},
		{`"label":"private-expected"`, "", "missing_key", field + "/2/label"},
		{`"label":`, `"private-key":1,"label":`, "unexpected_key", field + "/2"},
	} {
		checkJSONFailure(t, v, strings.Replace(document, tc.old, tc.replacement, 1), "content", tc.reason, tc.pointer)
	}
}

func TestJSONValidationSchemaOnly(t *testing.T) {
	const schema = `{"type":"object","properties":{"items":{"type":"array","minItems":1,"maxItems":1,
		"items":{"type":"object","properties":{"label":{"type":"string","enum":["blue","red"]}}}}}}`
	v, err := NewJSONValidation([]byte(schema), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range []string{`{}`, `{"items":[{"label":"blue"}]}`, `{"items":[{"label":"red"}]}`} {
		if got, failure := v.Check(doc); failure != nil || got != doc {
			t.Fatalf("schema-only check: %q, %v", got, failure)
		}
	}
	checkJSONFailure(t, v, `{"items":[]}`, "schema", "too_few_items", "/items")
	checkJSONFailure(t, v, `{"items":[{},{}]}`, "schema", "too_many_items", "/items")
	checkJSONFailure(t, v, `{"items":[{"label":"private-value"}]}`, "schema", "enum_mismatch", "/items/0/label")
	checkJSONFailure(t, v, `{"items":[{"private-key":0}]}`, "schema", "unexpected_key", "/items/0")
}

func TestJSONValidationStrictEncoding(t *testing.T) {
	// The standard decoder replaces an unpaired surrogate or bad UTF-8 by
	// U+FFFD. Neither invalid representation may match a real U+FFFD.
	v, err := NewJSONValidation(nil, []byte(`{"x":"\ufffd"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`\ud800`, `\udfff`, `\ud800\u0041`, `\ud800\ud800`, "\xff"} {
		checkJSONFailure(t, v, `{"x":"`+value+`"}`, "syntax", "invalid_unicode", "")
	}
	checkJSONFailure(t, v, `{"\ud800":0}`, "syntax", "invalid_unicode", "")
	checkJSONFailure(t, v, `{"x":`+strings.Repeat("[", 64)+"0"+strings.Repeat("]", 64)+"}", "syntax", "too_deep", "")
	const valid = `{"x":"\ud83d\ude00\\ud800\"`
	answer := valid + strings.Repeat("[", 70) + `"}`
	same := strings.Replace(answer, `\ud83d\ude00`, "😀", 1)
	v, err = NewJSONValidation(nil, []byte(same))
	if err != nil {
		t.Fatal(err)
	}
	if got, failure := v.Check(answer); failure != nil || got != answer {
		t.Fatalf("escaped content changed: %q, %v", got, failure)
	}
	for _, key := range []string{`a\u001b[0m`, `x\n`, strings.Repeat("x", 256)} {
		v, err := NewJSONValidation(nil, []byte(`{"`+key+`":null}`))
		if err != nil {
			t.Fatal(err)
		}
		checkJSONFailure(t, v, `{}`, "content", "missing_key", "")
	}
}
