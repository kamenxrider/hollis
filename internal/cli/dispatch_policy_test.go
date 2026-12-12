// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kamenxrider/hollis/internal/batch"
	"github.com/kamenxrider/hollis/internal/runner"
)

// The command still goes through real selection, discovery, wire choice and
// validation. Only listing and the child process are replaced by fixtures.
func newDispatchRecorder(t *testing.T) (*runner.ShortcutRunner, func() string) {
	t.Helper()
	r := runner.New()
	dir := t.TempDir()
	r.ShortcutsPath = filepath.Join(dir, "fixture")
	trace := filepath.Join(dir, "trace")
	t.Setenv("HOLLIS_FIXTURE_TRACE", trace)
	t.Setenv("HOLLIS_FIXTURE_MODE", "answer")
	const script = `#!/bin/sh
printf '%s|%s\n' "$2" "$4" >> "$HOLLIS_FIXTURE_TRACE"
case "$HOLLIS_FIXTURE_MODE" in
  missing) echo 'The shortcut could not be found' >&2; exit 1 ;;
  input) echo 'The input file could not be found' >&2; exit 1 ;;
  invalid) echo 'no object' ;;
  *) printf '{"answer":42}' ;;
esac
`
	if err := os.WriteFile(r.ShortcutsPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return r, func() string {
		data, err := os.ReadFile(trace)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(data)
	}
}

func TestRespondRouteDecisionReceipts(t *testing.T) {
	const cloud, device = "AFM Bridge - Cloud", "AFM Bridge - On-Device"
	const cloudJSON, deviceJSON = "AFM Bridge JSON - Cloud", "AFM Bridge JSON - On-Device"
	const custom = "Selected Workflow"
	overrides := map[string]string{"cloud": custom}
	for _, tc := range []struct {
		name      string
		model     string
		installed []string
		overrides map[string]string
		json      bool
		wantUsed  string
		wantTrace string
	}{
		{"text", "auto", []string{device, cloudJSON}, nil, false, "on-device", device + "|public.plain-text\n"},
		{"dictionary", "auto", []string{device, cloudJSON}, nil, true, "cloud", cloudJSON + "|public.json\n"},
		{"dictionary-alternative", "auto", []string{deviceJSON}, nil, true, "on-device", deviceJSON + "|public.json\n"},
		{"explicit-device", "on-device", []string{device, cloudJSON}, nil, true, "on-device", device + "|public.plain-text\n"},
		{"override", "cloud", []string{cloud, custom, cloudJSON}, overrides, true, "cloud", custom + "|public.plain-text\n"},
	} {
		for _, envelope := range []string{"--json", "--agent"} {
			t.Run(tc.name+"/"+envelope, func(t *testing.T) {
				stubConfigPath(t)
				stubResolution(t, tc.installed, true, 27)
				if err := saveConfig(config{Bridges: tc.overrides}); err != nil {
					t.Fatal(err)
				}
				r, trace := newDispatchRecorder(t)
				args := []string{"respond", "--model", tc.model, "fixture", envelope}
				if tc.json {
					args = append(args, "--format", "json")
				}
				out, _, err := runContextCommand(t, r, "", args...)
				var fields map[string]any
				if err != nil || json.Unmarshal([]byte(out), &fields) != nil || trace() != tc.wantTrace {
					t.Fatalf("out=%s err=%v trace=%q", out, err, trace())
				}
				if envelope == "--agent" {
					fields = fields["results"].(map[string]any)
				}
				if fields["model_requested"] != tc.model || fields["model_used"] != tc.wantUsed || fields["response"] != `{"answer":42}` {
					t.Fatalf("receipt=%v", fields)
				}
				if tc.model == "auto" && tc.wantUsed == "on-device" {
					if fields["fallback_reason"] != "shortcut_missing" {
						t.Fatalf("missing preflight reason: %v", fields)
					}
				} else if fields["fallback_reason"] != nil {
					t.Fatalf("unexpected fallback: %v", fields)
				}
				if tc.overrides != nil && (!strings.Contains(out, "configured text bridge") || strings.Contains(out, custom)) {
					t.Fatalf("configured transport disclosure: %s", out)
				}
			})
		}
	}
}

func TestRespondStopsWithoutSpeculativeDispatch(t *testing.T) {
	const cloud, device = "AFM Bridge - Cloud", "AFM Bridge - On-Device"
	const cloudJSON = "AFM Bridge JSON - Cloud"
	cloudOverride := map[string]string{"cloud": cloud}
	deviceOverride := map[string]string{"on-device": device}
	for _, tc := range []struct {
		name, mode, code string
		names            []string
		overrides        map[string]string
		wantTrace        string
	}{
		{"unknown-primary", "answer", "transport", nil, deviceOverride, ""},
		{"missing-transport", "answer", "transport", nil, cloudOverride, ""},
		{"ambiguous-primary", "answer", "usage", []string{cloud, cloud, device}, nil, ""},
		{"ambiguous-json", "answer", "usage", []string{cloudJSON, cloudJSON, device}, nil, ""},
		{"disappeared", "missing", "missing", []string{cloud, device}, nil, cloud + "|public.plain-text\n"},
		{"missing-input", "input", "shortcut_failed", []string{cloudJSON, device}, nil, cloudJSON + "|public.json\n"},
		{"invalid-override", "invalid", "invalid_json_output", []string{cloud, cloudJSON, device}, cloudOverride, cloud + "|public.plain-text\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubConfigPath(t)
			stubResolution(t, tc.names, tc.names != nil, 27)
			if tc.name == "missing-transport" {
				lookPath = func(string) (string, error) { return "", os.ErrNotExist }
			}
			if err := saveConfig(config{Bridges: tc.overrides}); err != nil {
				t.Fatal(err)
			}
			r, trace := newDispatchRecorder(t)
			t.Setenv("HOLLIS_FIXTURE_MODE", tc.mode)
			out, _, err := runContextCommand(t, r, "", "respond", "--model", "auto", "--format", "json", "--agent", "fixture")
			var receipt struct {
				Error struct{ Code string }
			}
			if err == nil || errorCode(err) != tc.code || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Error.Code != tc.code || trace() != tc.wantTrace {
				t.Fatalf("out=%s err=%v trace=%q", out, err, trace())
			}
		})
	}
}

func TestBatchDecisionRespectsTextRoute(t *testing.T) {
	const device = "AFM Bridge - On-Device"
	for _, tc := range []struct {
		name      string
		installed []string
		wantTrace string
	}{
		{"text", []string{device, "AFM Bridge JSON - Cloud"}, device + "|public.plain-text\n"},
		{"dictionary-only", []string{"AFM Bridge JSON - On-Device"}, ""},
		{"ambiguous", []string{device, device}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubConfigPath(t)
			stubResolution(t, tc.installed, true, 27)
			r, trace := newDispatchRecorder(t)
			job := batchTestPlan(t, runner.ModelOnDevice, "one.txt")
			item := job.Items[0]
			executor := &hollisBatchExecutor{newRunner: func() runner.Runner { return r }}
			result, err := executor.Execute(t.Context(), batch.ExecutionRequest{
				Model: job.Model, Kind: item.Kind, SourcePath: item.SourcePath, InputSHA256: item.InputSHA256,
				InstructionSource: job.InstructionSource, InstructionSHA256: job.InstructionSHA256,
			})
			if (err == nil) != (tc.wantTrace != "") || trace() != tc.wantTrace || (err == nil && result.ModelUsed != job.Model) {
				t.Fatalf("result=%+v err=%v trace=%q", result, err, trace())
			}
		})
	}
}
