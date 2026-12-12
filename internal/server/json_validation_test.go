// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kamenxrider/hollis/internal/runner"
)

var validationEndpoints = []struct{ path, input, format string }{
	{"/v1/chat/completions", `"messages":[{"role":"user","content":"Return an object."}]`, `,"response_format":{"type":"json_object"}`},
	{"/v1/responses", `"input":"Return an object."`, `,"text":{"format":{"type":"json_object"}}`},
}

func TestHollisValidationSuppressesShortcutExcerpts(t *testing.T) {
	// Fabricate an Apple rate-limit response using a local process. Even a
	// sanitized diagnostic may contain excerpts of a rejected answer.
	const diagnostic = "Error: You have reached the usage limit for this model. Please try again later."
	bridge := runner.New()
	bridge.ShortcutsPath = filepath.Join(t.TempDir(), "shortcuts")
	if err := os.WriteFile(bridge.ShortcutsPath, []byte("#!/bin/sh\nprintf '%s' '"+diagnostic+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, failure := bridge.Run(t.Context(), runner.ModelCloud, "fixture")
	for _, ep := range validationEndpoints {
		body := `{"model":"cloud",` + ep.input + ep.format + `,"hollis_validation":{"expected":{}}}`
		r := &objectRunner{err: failure}
		res := post(t, NewUnauthenticated(r).Handler(), ep.path, body)
		if res.Code != http.StatusTooManyRequests || r.calls != 1 || strings.Contains(res.Body.String(), diagnostic) || strings.Contains(res.Body.String(), "apple_stdout") {
			t.Fatalf("status=%d calls=%d body=%s", res.Code, r.calls, res.Body)
		}
		assertAPIError(t, res, "rate_limit_error", "rate_limited")
	}
}

func TestHollisValidationPreflight(t *testing.T) {
	const valid = `,"hollis_validation":{"expected":{}}`
	for _, ep := range validationEndpoints {
		body := `{"model":"cloud",` + ep.input
		object := body + ep.format
		for _, tc := range []struct{ name, request string }{
			{"text", body + valid + `}`},
			{"local", `{"model":"local",` + ep.input + ep.format + valid + `}`},
			{"guided", strings.TrimSuffix(guidedBodies(guidedTestSchema)[ep.path], "}") + valid + `}`},
			{"stream", object + valid + `,"stream":true}`},
			{"tools", object + valid + `,"tools":[]}`},
			{"image", object + valid + `,"image_generation":{}}`},
			{"duplicate extension", object + valid + valid + `}`},
			{"null", object + `,"hollis_validation":null}`},
			{"array", object + `,"hollis_validation":[]}`},
			{"empty", object + `,"hollis_validation":{}}`},
			{"unrecognized", object + `,"hollis_validation":{"expected":{},"private_marker":true}}`},
			{"duplicate schema", object + `,"hollis_validation":{"schema":` + guidedTestSchema + `,"schema":` + guidedTestSchema + `}}`},
			{"duplicate expected", object + `,"hollis_validation":{"expected":{},"\u0065xpected":{}}}`},
			{"null schema", object + `,"hollis_validation":{"schema":null,"expected":{}}}`},
			{"null expected", object + `,"hollis_validation":{"expected":null}}`},
			{"invalid schema", object + `,"hollis_validation":{"schema":{"type":"private_marker"}}}`},
			{"array expected", object + `,"hollis_validation":{"expected":[]}}`},
			{"duplicate key", object + `,"hollis_validation":{"expected":{"private_marker":1,"private_marker":2}}}`},
			{"invalid UTF-8", object + `,"hollis_validation":{"expected":{"private_marker":"` + "\xff" + `"}}}`},
			{"conflict", object + `,"hollis_validation":{"schema":` + guidedTestSchema + `,"expected":{"private_marker":1}}}`},
		} {
			t.Run(ep.path+"/"+tc.name, func(t *testing.T) {
				r := &objectRunner{}
				res := post(t, NewUnauthenticated(r).Handler(), ep.path, tc.request)
				if r.calls != 0 || res.Code != http.StatusBadRequest || strings.Contains(res.Body.String(), "private_marker") {
					t.Fatalf("status=%d calls=%d body=%s", res.Code, r.calls, res.Body)
				}
				assertAPIError(t, res, "invalid_request_error", "unsupported_parameter")
			})
		}
	}
}

func TestHollisValidationKeepsPromptAndOutput(t *testing.T) {
	const answer = `{ "age": 36, "name" : "Ada" }`
	for _, ep := range validationEndpoints {
		body := `{"model":"cloud",` + ep.input + ep.format
		baseline := &objectRunner{output: answer}
		before := post(t, NewUnauthenticated(baseline).Handler(), ep.path, body+`}`)
		if before.Code != http.StatusOK || baseline.calls != 1 {
			t.Fatalf("baseline status=%d calls=%d", before.Code, baseline.calls)
		}
		for _, fields := range []string{
			`"schema":` + guidedTestSchema,
			`"expected":` + guidedTestPayload,
			`"schema":` + guidedTestSchema + `,"expected":` + guidedTestPayload,
		} {
			r := &objectRunner{output: "```json\n" + answer + "\n```"}
			res := post(t, NewUnauthenticated(r).Handler(), ep.path, body+`,"hollis_validation":{`+fields+`}}`)
			if res.Code != http.StatusOK || r.calls != 1 || r.prompt != baseline.prompt {
				t.Fatalf("path=%s status=%d calls=%d prompt=%q body=%s", ep.path, res.Code, r.calls, r.prompt, res.Body)
			}
			var got struct {
				Choices []struct{ Message struct{ Content string } }
				Output  []struct{ Content []struct{ Text string } }
			}
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if ep.path == "/v1/chat/completions" {
				if len(got.Choices) != 1 || got.Choices[0].Message.Content != answer {
					t.Fatalf("chat response=%s", res.Body)
				}
			} else if len(got.Output) != 1 || len(got.Output[0].Content) != 1 || got.Output[0].Content[0].Text != answer {
				t.Fatalf("responses response=%s", res.Body)
			}
		}
	}
}

func TestHollisValidationRejectsWithoutDisclosureOrRetry(t *testing.T) {
	for _, ep := range validationEndpoints {
		body := `{"model":"cloud",` + ep.input + ep.format + `,"hollis_validation":{"schema":` + guidedTestSchema + `,"expected":{"name":"private_expected"}}}`
		for _, tc := range []struct {
			output, stage, reason, pointer string
			err                            error
		}{
			{`{"name":"private_reply"}`, "content", "value_mismatch", "/name", nil},
			{`{"name":false}`, "schema", "wrong_type", "/name", nil},
			{`{}`, "schema", "missing_key", "/name", nil},
			{`{"name":"private_expected","private_key":2}`, "schema", "unexpected_key", "", nil},
			{`{"name":"private_reply","name":"private_expected"}`, "syntax", "duplicate_key", "", nil},
			{`{"private_malformed":`, "syntax", "invalid_object", "", nil},
			{`{"name":"private_reply` + "\xff" + `"}`, "syntax", "invalid_unicode", "", nil},
			{"", "syntax", "invalid_object", "", nil},
			{"private_empty", "syntax", "invalid_object", "", &runner.Error{Kind: runner.KindNoOutput}},
		} {
			t.Run(ep.path+"/"+tc.reason, func(t *testing.T) {
				r := &objectRunner{output: tc.output, err: tc.err}
				res := post(t, NewUnauthenticated(r).Handler(), ep.path, body)
				if res.Code != http.StatusBadGateway || r.calls != 1 || strings.Contains(r.prompt, "private_") || strings.Contains(res.Body.String(), "private_") || strings.Contains(res.Body.String(), "raw_response") {
					t.Fatalf("status=%d calls=%d prompt=%q body=%s", res.Code, r.calls, r.prompt, res.Body)
				}
				assertAPIError(t, res, "server_error", "invalid_json_output")
				var got struct {
					Error struct {
						Details struct {
							Model      string `json:"model_used"`
							Validation struct{ Stage, Reason, Pointer string }
						}
					}
				}
				if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				details := got.Error.Details
				failure := details.Validation
				if details.Model != "cloud" || failure.Stage != tc.stage || failure.Reason != tc.reason || failure.Pointer != tc.pointer {
					t.Fatalf("unexpected failure body=%s", res.Body)
				}
			})
		}
	}
}
