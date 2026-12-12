// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/kamenxrider/hollis/internal/jsonoutput"
	"github.com/kamenxrider/hollis/internal/runner"
)

const validationSchemaFixture = `{"type":"object","properties":{"tag":{"type":"string","description":"private-schema-text"}},"required":["tag"],"additionalProperties":false}`

func TestRespondValidationKeepsContractsLocal(t *testing.T) {
	stubConfigPath(t)
	const answer = `{ "tag": "blue" }`
	schema := writeRespondFile(t, "schema.json", validationSchemaFixture)
	expected := writeRespondFile(t, "expected.json", `{"tag":"blue"}`)
	for _, tc := range []struct {
		name, model string
		flags       []string
	}{
		{"schema", "cloud", []string{"--validate-schema", schema}},
		{"expected", "cloud-pro", []string{"--expect-json", expected, "-q"}},
		{"both", "cloud", []string{"--validate-schema", schema, "--expect-json", expected, "--json"}},
		{"agent", "on-device", []string{"--expect-json", expected, "--agent", "--select", "response"}},
		{"select", "chatgpt", []string{"--validate-schema", schema, "--json", "--select", "response"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recordingRunner{response: "```json\n" + answer + "\n```"}
			args := append([]string{"respond", "-m", tc.model, "--format", "json", "Return an object."}, tc.flags...)
			out, notes, err := runContextCommand(t, r, "", args...)
			if err != nil || r.calls != 1 || string(r.requested[0]) != tc.model ||
				r.prompts[0] != "Prompt:\nReturn an object.\n\nInstructions:\n"+jsonoutput.Instruction {
				t.Fatalf("err=%v runner=%+v", err, r)
			}
			if strings.Contains(out+notes, "private-schema-text") || strings.Contains(out+notes, expected) {
				t.Fatalf("exposed contract in %q %q", out, notes)
			}
			if tc.name == "schema" || tc.name == "expected" {
				if out != answer+"\n" {
					t.Fatalf("human output=%q", out)
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if tc.name == "agent" {
				got, _ = got["results"].(map[string]any)
			}
			if got["response"] != answer || (tc.name != "both" && len(got) != 1) ||
				(tc.name == "both" && got["model_used"] != tc.model) {
				t.Fatalf("unexpected envelope %s", out)
			}
		})
	}
}

func TestRespondValidationRejectsBeforeDispatch(t *testing.T) {
	stubConfigPath(t)
	dir := t.TempDir()
	valid := writeRespondFile(t, "expected.json", `{"tag":"private-expected-text"}`)
	schema := writeRespondFile(t, "schema.json", validationSchemaFixture)
	invalid := writeRespondFile(t, "malformed.json", `{"tag":"private-expected-text"`)
	empty := writeRespondFile(t, "empty.json", "")
	oversized := writeRespondFile(t, "oversized.json", "{}"+strings.Repeat(" ", (64<<10)-1))
	linked, fifo := filepath.Join(dir, "link"), filepath.Join(dir, "fifo")
	if err := os.Symlink(valid, linked); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(filepath.Dir(valid), alias); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := [][]string{
		{"--validate-schema", schema, "--format", "text"},
		{"--expect-json", valid, "--format", "text"},
		{"--expect-json", valid, "--model", "local"},
		{"--expect-json", valid, "--schema", schema},
		{"--validate-schema", schema, "--stream"},
		{"--validate-schema", schema, "--retry=1"},
		{"--expect-json", valid, "--code"},
		{"--validate-schema", valid},
		{"--validate-schema", schema, "--expect-json", writeRespondFile(t, "conflict.json", `{"tag":123}`)},
	}
	for _, flag := range []string{"--validate-schema", "--expect-json"} {
		for _, path := range []string{"", "-", filepath.Join(dir, "missing"), dir, fifo, linked,
			filepath.Join(alias, filepath.Base(valid)), oversized, empty, invalid} {
			cases = append(cases, []string{flag, path})
		}
	}
	for _, extra := range cases {
		r := &recordingRunner{response: `{"tag":"private-expected-text"}`}
		args := append([]string{"respond", "--agent", "-m", "cloud", "--format", "json", "hi"}, extra...)
		out, notes, err := runContextCommand(t, r, "", args...)
		if ExitCode(err) != 2 || r.calls != 0 {
			t.Fatalf("args=%q err=%v calls=%d", args, err, r.calls)
		}
		if strings.Contains(out+notes+err.Error(), "private-") || strings.Contains(out+notes+err.Error(), dir) {
			t.Fatalf("input leak: %q %q %v", out, notes, err)
		}
	}
}

func TestRespondValidationFailuresArePrivate(t *testing.T) {
	stubConfigPath(t)
	schema := writeRespondFile(t, "schema.json", validationSchemaFixture)
	expected := writeRespondFile(t, "expected.json", `{"tag":"private-expected-text"}`)
	for _, tc := range []struct {
		name, output, stage, reason, pointer string
		runErr                               error
	}{
		{"malformed", "private-answer-text", "syntax", "invalid_object", "", nil},
		{"no-output", "", "syntax", "invalid_object", "", &runner.Error{Kind: runner.KindNoOutput, Stderr: "private-answer-text"}},
		{"schema", `{"tag":["private-answer-text"]}`, "schema", "wrong_type", "/tag", nil},
		{"content", `{"tag":"private-answer-text"}`, "content", "value_mismatch", "/tag", nil},
		{"unexpected", `{"tag":"blue","private-answer-text":true}`, "schema", "unexpected_key", "", nil},
	} {
		for _, mode := range []string{"human", "--json", "--agent"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				r := &recordingRunner{response: tc.output, err: tc.runErr, used: runner.ModelOnDevice}
				args := []string{"respond", "-m", "auto", "--format", "json", "--validate-schema", schema, "--expect-json", expected, "hi"}
				if mode != "human" {
					args = append(args, mode, "--quiet", "--select", "response")
				}
				out, notes, err := runContextCommand(t, r, "", args...)
				if r.calls != 1 || r.prompts[0] != "Prompt:\nhi\n\nInstructions:\n"+jsonoutput.Instruction ||
					ExitCode(err) != 5 || errorCode(err) != "invalid_json_output" {
					t.Fatalf("err=%v runner=%+v", err, r)
				}
				for _, secret := range []string{"private-", "raw_response", "Raw answer:", expected, schema} {
					if strings.Contains(out+notes+err.Error(), secret) {
						t.Fatalf("diagnostic leaked %q: %q %q %v", secret, out, notes, err)
					}
				}
				if mode == "human" {
					if out != "" || err.Error() == "" {
						t.Fatalf("human output=%q err=%v", out, err)
					}
					return
				}
				var got struct {
					Error struct {
						Code    string `json:"code"`
						Details struct {
							Model      string            `json:"model_used"`
							Validation map[string]string `json:"validation"`
						} `json:"details"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(out), &got); err != nil {
					t.Fatal(err)
				}
				d := got.Error.Details
				if got.Error.Code != "invalid_json_output" || d.Model != "on-device" || len(d.Validation) != 3 ||
					d.Validation["stage"] != tc.stage || d.Validation["reason"] != tc.reason || d.Validation["pointer"] != tc.pointer {
					t.Fatalf("unexpected failure %s", out)
				}
			})
		}
	}
}

func TestRespondValidationWireAndFileLimits(t *testing.T) {
	stubConfigPath(t)
	padded := func(content string) string {
		return content + strings.Repeat(" ", (64<<10)-len(content))
	}
	schema := writeRespondFile(t, "schema.json", padded(validationSchemaFixture))
	expected := writeRespondFile(t, "expected.json", padded(`{"tag":"private-expected-text"}`))
	for _, tc := range []struct {
		mode, bridge, wire string
	}{
		{"--agent", "AFM Bridge JSON - Cloud", "public.json"},
		{"--json", "AFM Bridge - Cloud", "public.plain-text"},
		{"--quiet", "AFM Bridge - Cloud", "public.plain-text"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			installed := []string{"AFM Bridge - Cloud"}
			if tc.wire == "public.json" {
				installed = append(installed, tc.bridge)
			}
			stubResolution(t, installed, true, 27)
			dir := t.TempDir()
			capture := filepath.Join(dir, "calls")
			t.Setenv("VALIDATION_CAPTURE", capture)
			r := runner.New()
			r.ShortcutsPath = filepath.Join(dir, "shortcuts")
			script := `#!/bin/sh
printf '%s\n' "$@" >> "$VALIDATION_CAPTURE"
cat "$6" >> "$VALIDATION_CAPTURE"
printf '%s' '{"tag":"private-answer-text"}'
`
			if err := os.WriteFile(r.ShortcutsPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			out, notes, err := runContextCommand(t, r, "", "respond", "-m", "cloud", "--format", "json",
				"--validate-schema", schema, "--expect-json", expected, tc.mode, "Return an object.")
			if ExitCode(err) != 5 || errorCode(err) != "invalid_json_output" {
				t.Fatalf("out=%q notes=%q err=%v", out, notes, err)
			}
			raw, readErr := os.ReadFile(capture)
			if readErr != nil {
				t.Fatal(readErr)
			}
			argv := strings.SplitN(string(raw), "\n", 7)
			if len(argv) != 7 || argv[0] != "run" || argv[1] != tc.bridge || argv[2] != "--output-type" ||
				argv[3] != tc.wire || argv[4] != "--input-path" || argv[5] == "" ||
				argv[6] != "Prompt:\nReturn an object.\n\nInstructions:\n"+jsonoutput.Instruction {
				t.Fatalf("unexpected launch count, transport, or prompt: %q", raw)
			}
			if strings.Contains(string(raw)+out+notes+err.Error(), "private-") {
				t.Fatalf("leaked data: %q %q %q %v", raw, out, notes, err)
			}
			if tc.mode == "--quiet" {
				if out != "" || strings.Contains(notes, "JSON bridge missing") {
					t.Fatalf("unexpected quiet output: %q %q", out, notes)
				}
			} else if strings.Contains(out, "json_bridge_hint") != (tc.wire == "public.plain-text") {
				t.Fatalf("unexpected bridge hint: %q", out)
			}
		})
	}
}

func TestRespondValidationDoesNotEchoTransportOutput(t *testing.T) {
	stubConfigPath(t)
	stubResolution(t, []string{"AFM Bridge - Cloud", "AFM Bridge JSON - Cloud"}, true, 27)
	expected := writeRespondFile(t, "expected.json", `{"tag":"private-expected-text"}`)
	dir := t.TempDir()
	capture := filepath.Join(dir, "calls")
	t.Setenv("VALIDATION_CAPTURE", capture)
	r := runner.New()
	r.ShortcutsPath = filepath.Join(dir, "shortcuts")
	script := `#!/bin/sh
echo call >> "$VALIDATION_CAPTURE"
echo 'private-answer-text'
echo 'Error: rate limit private-error-text' >&2
exit 1
`
	if err := os.WriteFile(r.ShortcutsPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	out, notes, err := runContextCommand(t, r, "", "respond", "-m", "cloud", "--format", "json",
		"--expect-json", expected, "--agent", "hi")
	calls, readErr := os.ReadFile(capture)
	if readErr != nil || string(calls) != "call\n" || ExitCode(err) != 5 || errorCode(err) != "rate_limited" {
		t.Fatalf("calls=%q readErr=%v err=%v out=%q", calls, readErr, err, out)
	}
	for _, secret := range []string{"private-", "apple_stdout", "apple_stderr", "raw_response", "invalid_json_output"} {
		if strings.Contains(out+notes+err.Error(), secret) {
			t.Fatalf("unsafe transport error: %q %q %v", out, notes, err)
		}
	}
}
