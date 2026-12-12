// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kamenxrider/hollis/internal/runner"
)

// Append every launch. A correct final model must never conceal a second run.
func receiptTransport(t *testing.T, raw string) (*runner.ShortcutRunner, func() string) {
	t.Helper()
	dir := t.TempDir()
	trace := filepath.Join(dir, "calls")
	t.Setenv("HTTP_FIXTURE_TRACE", trace)
	t.Setenv("HTTP_FIXTURE_OUTPUT", raw)
	r := runner.New()
	r.ShortcutsPath = filepath.Join(dir, "fixture")
	const script = `#!/bin/sh
printf '%s|%s\n' "$2" "$4" >> "$HTTP_FIXTURE_TRACE"
printf '%s' "$HTTP_FIXTURE_OUTPUT"
`
	if err := os.WriteFile(r.ShortcutsPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trace, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return r, func() string {
		t.Helper()
		got, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
}

var receiptEndpoints = []struct {
	path, body, format string
}{
	{"/v1/chat/completions", `"messages":[{"role":"user","content":"test"}]`, `,"response_format":{"type":"json_object"}`},
	{"/v1/responses", `"input":"test"`, `,"text":{"format":{"type":"json_object"}}`},
}

func TestHTTPRouteReceipt(t *testing.T) {
	for _, inventory := range []struct {
		name       string
		text, dict runner.Model
	}{
		{"cloud", runner.ModelCloud, runner.ModelCloud},
		{"device", runner.ModelOnDevice, runner.ModelOnDevice},
		{"asymmetric", runner.ModelOnDevice, runner.ModelCloud},
		{"text-only", runner.ModelCloud, ""},
	} {
		for _, endpoint := range receiptEndpoints {
			for _, model := range []runner.Model{"", runner.ModelAuto, inventory.text} {
				for _, object := range []bool{false, true} {
					name := fmt.Sprintf("%s%s/model=%s/object=%t", inventory.name, endpoint.path, model, object)
					t.Run(name, func(t *testing.T) {
						r, trace := receiptTransport(t, `{"ok":true}`)
						r.BridgeRefs = map[runner.Model]string{inventory.text: "text-" + string(inventory.text)}
						r.JSONDiscoveryKnown = true
						if inventory.dict != "" {
							r.JSONBridgeRefs = map[runner.Model]string{inventory.dict: "dict-" + string(inventory.dict)}
						}
						s := NewUnauthenticated(r)
						s.Available = map[string]bool{string(inventory.text): true}
						body := "{" + endpoint.body
						if model != "" {
							body += fmt.Sprintf(`,"model":%q`, model)
						}
						if object {
							body += endpoint.format
						}
						want := inventory.text
						wantTrace := "text-" + string(want) + "|public.plain-text\n"
						dictionary := object && inventory.dict != "" && (model == "" || model == runner.ModelAuto || model == inventory.dict)
						if dictionary {
							want = inventory.dict
							wantTrace = "dict-" + string(want) + "|public.json\n"
						}
						res := post(t, s.Handler(), endpoint.path, body+"}")
						var got struct {
							Model runner.Model
							Hint  string `json:"json_bridge_hint"`
						}
						if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
							t.Fatal(err)
						}
						if calls := trace(); res.Code != http.StatusOK || calls != wantTrace || got.Model != want || (got.Hint != "") != (object && !dictionary) {
							t.Fatalf("status=%d calls=%q model=%q hint=%q, want one %q and model=%q", res.Code, calls, got.Model, got.Hint, wantTrace, want)
						}
					})
				}
			}
		}
	}
}

func TestHTTPRouteReceiptInvalidObject(t *testing.T) {
	for _, endpoint := range receiptEndpoints {
		for _, raw := range []string{"", "not an object"} {
			t.Run(endpoint.path+"/"+raw, func(t *testing.T) {
				r, trace := receiptTransport(t, raw)
				r.BridgeRefs = map[runner.Model]string{runner.ModelCloud: "text"}
				r.JSONDiscoveryKnown = true
				res := post(t, NewUnauthenticated(r).Handler(), endpoint.path, "{"+endpoint.body+endpoint.format+"}")
				var got struct {
					Error struct {
						Code    string
						Details map[string]string
					}
				}
				if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				wantRaw, present := got.Error.Details["raw_response"]
				if calls := trace(); res.Code != http.StatusBadGateway || got.Error.Code != "invalid_json_output" || !present || wantRaw != raw || got.Error.Details["json_bridge_hint"] == "" || calls != "text|public.plain-text\n" {
					t.Fatalf("status=%d calls=%q body=%s", res.Code, calls, res.Body)
				}
			})
		}
	}
}

func TestHTTPRouteReceiptLocalObject(t *testing.T) {
	for _, raw := range []string{`{"ok":true}`, "```json\n{}\n```"} {
		r := &nativeFake{complete: func(context.Context, string) (runner.Completion, error) {
			return runner.Completion{Text: raw, Model: runner.ModelLocal}, nil
		}}
		s := NewUnauthenticated(r)
		chat := receiptEndpoints[0]
		res := post(t, s.Handler(), chat.path, `{"model":"local",`+chat.body+chat.format+"}")
		if strings.HasPrefix(raw, "{") {
			if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"model":"local"`) {
				t.Fatalf("status=%d body=%s", res.Code, res.Body)
			}
		} else if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), "invalid_json_output") {
			t.Fatalf("status=%d body=%s", res.Code, res.Body)
		}
		responses := receiptEndpoints[1]
		res = post(t, s.Handler(), responses.path, `{"model":"local",`+responses.body+responses.format+"}")
		if res.Code != http.StatusBadRequest || r.calls.Load() != 1 {
			t.Fatalf("status=%d calls=%d", res.Code, r.calls.Load())
		}
	}
}
