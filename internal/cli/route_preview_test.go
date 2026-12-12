// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kamenxrider/hollis/internal/runner"
)

func TestDiscoveryLeavesConfigurationUntouched(t *testing.T) {
	clearDefaultEnvironment(t)
	oldBuild := macosBuild
	macosBuild = func() string { return "fixture" }
	t.Cleanup(func() { macosBuild = oldBuild })
	for _, args := range [][]string{
		{"doctor", "--json"}, {"models", "--agent"}, {"doctor", "--model", "cloud", "--json"},
		{"doctor", "--preview", "json", "--json"}, {"config", "show"}, {"image", "styles"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			stubConfigPath(t)
			stubResolution(t, allImportedNames(), true, 27)
			path, err := configPath()
			if err != nil {
				t.Fatal(err)
			}
			const body = `{"default_model":"cloud"}`
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(path)
			for name, mode := range map[string]os.FileMode{dir: 0o750, path: 0o640} {
				if err := os.Chmod(name, mode); err != nil {
					t.Fatal(err)
				}
			}
			out, err := runFirstRunCommand(t, &setupStatusRunner{}, args...)
			if err != nil {
				t.Fatalf("command failed: %v %s", err, out)
			}
			for name, mode := range map[string]os.FileMode{dir: 0o750, path: 0o640} {
				if info, err := os.Stat(name); err != nil || info.Mode().Perm() != mode {
					t.Errorf("mode changed: want %o, got %v, err=%v", mode, info, err)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("new state: %v %v", entries, err)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != body {
				t.Fatalf("config changed: %q %v", raw, err)
			}
		})
	}
}

func TestModelsDiscoveryFailureRetainsExplicitConfiguredDevice(t *testing.T) {
	stubConfigPath(t)
	stubResolution(t, nil, false, 27)
	if err := saveConfig(config{Bridges: map[string]string{"on-device": "private fixture"}}); err != nil {
		t.Fatal(err)
	}
	r := &setupStatusRunner{}
	out, err := runFirstRunCommand(t, r, "models", "--json")
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[string]map[string]any)
	for _, row := range modelRows(t, out, "--json") {
		rows[row["model"].(string)] = row
	}
	if rows["auto"]["reason_code"] != "discovery_unknown" {
		t.Fatalf("auto reason: %v", rows["auto"])
	}
	for _, model := range []string{"auto", "on-device"} {
		got, err := runSetupFixture(t, r, "doctor", "--model", model, "--preview", "text", "--json")
		ready := model == "on-device"
		if (err == nil) != ready || rows[model]["available"] != ready {
			t.Fatalf("model=%s err=%v rows=%v preview=%v", model, err, rows[model], got)
		}
		options := rows[model]["operations"].(map[string]any)
		want := "unknown"
		if ready {
			want = "configured-unverified"
		}
		for _, raw := range []any{options["text"], got["decision"]} {
			d := raw.(map[string]any)
			if d["evidence"] != want || d["available"] != ready || (ready && d["source"] != want) {
				t.Fatalf("model=%s unexpected decision: %v", model, d)
			}
		}
	}
}

func TestDoctorPreviewAsymmetric(t *testing.T) {
	stubConfigPath(t)
	stubResolution(t, []string{"AFM Bridge - On-Device", "AFM Bridge JSON - Cloud"}, true, 27)
	for _, tc := range []struct{ operation, model, wire string }{
		{"text", "on-device", "public.plain-text"},
		{"json", "cloud", "public.json"},
	} {
		out, err := runFirstRunCommand(t, &setupStatusRunner{}, "doctor", "--preview", tc.operation, "--model", "auto", "--json")
		var got struct {
			Decision struct {
				Model  runner.Model
				Output string `json:"output_type"`
			}
			Source string `json:"selection_source"`
			Tested *bool  `json:"inference_tested"`
		}
		if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Source != "command" || got.Tested == nil || *got.Tested ||
			string(got.Decision.Model) != tc.model || got.Decision.Output != tc.wire || strings.Contains(out, "AFM Bridge") {
			t.Fatalf("operation=%s err=%v out=%s", tc.operation, err, out)
		}
	}
}

func TestDoctorPreviewChoiceAndProjection(t *testing.T) {
	for _, tc := range []struct {
		name, operation, saved, env, flag, source, model string
	}{
		{"default", "text", "", "", "", "default", "cloud"},
		{"config", "text", "on-device", "", "", "config", "on-device"},
		{"environment", "text", "cloud", "on-device", "", "environment", "on-device"},
		{"flag", "text", "cloud", "invalid", "on-device", "command", "on-device"},
		{"saved auto image", "image-input", "auto", "", "", "default", "cloud"},
		{"schema", "schema", "cloud", "local", "", "environment", "local"},
	} {
		for _, mode := range []string{"--json", "--agent"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				clearDefaultEnvironment(t)
				stubConfigPath(t)
				stubResolution(t, allImportedNames(), true, 27)
				if tc.saved != "" {
					if err := saveConfig(config{DefaultModel: tc.saved}); err != nil {
						t.Fatal(err)
					}
				}
				if tc.env != "" {
					t.Setenv("HOLLIS_MODEL", tc.env)
				}
				args := []string{"doctor", "--preview", tc.operation, mode, "--select", "selection_source,decision.model,inference_tested"}
				if tc.flag != "" {
					args = append(args, "--model", tc.flag)
				}
				r := &setupStatusRunner{status: runner.LocalStatus{Available: true, ContextSize: 4096}}
				got, err := runSetupFixture(t, r, args...)
				if err != nil {
					t.Fatalf("preview failed: %v %v", err, got)
				}
				if mode == "--agent" {
					got = got["results"].(map[string]any)
				}
				decision := got["decision"].(map[string]any)
				if len(got) != 3 || len(decision) != 1 || decision["model"] != tc.model ||
					got["selection_source"] != tc.source || got["inference_tested"] != false {
					t.Fatalf("unexpected projection: %v", got)
				}
			})
		}
	}
}

func TestDoctorPreviewRefusals(t *testing.T) {
	const cloudJSON = "AFM Bridge JSON - Cloud"
	for _, tc := range []struct {
		name, operation, model, evidence string
		names                            []string
		listOK                           bool
	}{
		{"unknown primary", "text", "auto", "unknown", nil, false},
		{"duplicate primary", "json", "auto", "ambiguous", []string{cloudJSON, cloudJSON, "AFM Bridge - On-Device"}, true},
		{"forbidden cloud", "json", "on-device", "absent", []string{cloudJSON}, true},
		{"unsupported image", "image-input", "auto", "unsupported", allImportedNames(), true},
		{"local unavailable", "text", "local", "native-status", allImportedNames(), true},
		{"local json", "json", "local", "unsupported", allImportedNames(), true},
		{"cloud schema", "schema", "cloud", "unsupported", allImportedNames(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubConfigPath(t)
			stubResolution(t, tc.names, tc.listOK, 27)
			got, err := runSetupFixture(t, &setupStatusRunner{}, "doctor", "--model", tc.model, "--preview", tc.operation,
				"--agent", "--select", "decision.evidence,decision.available,decision.model")
			if err == nil || got["error"] == nil {
				t.Fatalf("expected refusal with error: %v", got)
			}
			d := got["results"].(map[string]any)["decision"].(map[string]any)
			if d["evidence"] != tc.evidence || d["available"] != false || d["model"] != nil {
				t.Fatalf("unexpected refusal: %v", got)
			}
		})
	}
}

func TestDoctorPreviewImageGeneration(t *testing.T) {
	stubConfigPath(t)
	stubResolution(t, []string{"private image", "private fixed"}, true, 27)
	t.Setenv("HOLLIS_MODEL", "local")
	for _, tc := range []struct {
		fixed    map[string]string
		protocol string
	}{
		{nil, "json"},
		{map[string]string{"animation": "private fixed"}, "text"},
	} {
		if err := saveConfig(config{ImageBridge: "private image", ImageBridges: tc.fixed}); err != nil {
			t.Fatal(err)
		}
		got, err := runSetupFixture(t, &setupStatusRunner{}, "doctor", "--preview", "image-generation", "--json")
		raw, _ := json.Marshal(got)
		if err != nil || got["route"] != "image_generation" || got["input_protocol"] != tc.protocol ||
			got["style"] != "animation" || got["replay"] != "none" || got["inference_tested"] != false ||
			len(got["tools"].([]any)) != 0 || strings.Contains(string(raw), "private") {
			t.Fatalf("unexpected image preview: %v %v", got, err)
		}
	}
	if _, err := runFirstRunCommand(t, &setupStatusRunner{}, "doctor", "--preview", "image-generation", "--model", "cloud"); ExitCode(err) != 2 {
		t.Fatalf("image generation accepted a text model: %v", err)
	}
}

func TestDoctorAndModelsOperationEvidence(t *testing.T) {
	const cloud = "AFM Bridge - Cloud"
	const dict = "AFM Bridge JSON - Cloud"
	for _, tc := range []struct {
		name                                         string
		names                                        []string
		override, textEvidence, objectEvidence, wire string
	}{
		{"dictionary only", []string{dict}, "", "absent", "listed", "public.json"},
		{"text only", []string{cloud}, "", "listed", "listed", "public.plain-text"},
		{"duplicate", []string{cloud, cloud, dict}, "", "ambiguous", "listed", "public.json"},
		{"stale override", []string{cloud, dict}, "renamed", "absent", "absent", ""},
		{"custom text", []string{"custom", dict}, "custom", "listed", "listed", "public.plain-text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubConfigPath(t)
			stubResolution(t, tc.names, true, 27)
			if tc.override != "" {
				if err := saveConfig(config{Bridges: map[string]string{"cloud": tc.override}}); err != nil {
					t.Fatal(err)
				}
			}
			const selection = "operations.text.evidence,operations.json_object.evidence,operations.json_object.output_type"
			for _, mode := range []string{"--json", "--agent"} {
				out, err := runFirstRunCommand(t, &setupStatusRunner{}, "models", mode, "--select", "model,"+selection)
				if err != nil {
					t.Fatal(err)
				}
				var model map[string]any
				for _, row := range modelRows(t, out, mode) {
					if row["model"] == "cloud" {
						model = row
					}
				}
				got, err := runSetupFixture(t, &setupStatusRunner{}, "doctor", "--model", "cloud", mode, "--select", selection+",reason_code")
				if (err == nil) != (tc.textEvidence == "listed") {
					t.Fatalf("selected text gate: %v %v", err, got)
				}
				if mode == "--agent" {
					got = got["results"].(map[string]any)
				}
				if tc.textEvidence == "ambiguous" && got["reason_code"] != "ambiguous_bridge" {
					t.Fatalf("duplicate described incorrectly: %v", got)
				}
				for _, row := range []map[string]any{got, model} {
					ops := row["operations"].(map[string]any)
					text := ops["text"].(map[string]any)
					object := ops["json_object"].(map[string]any)
					wire, _ := object["output_type"].(string)
					if text["evidence"] != tc.textEvidence || object["evidence"] != tc.objectEvidence || wire != tc.wire {
						t.Fatalf("unexpected operation diagnostics: %v", row)
					}
				}
			}
		})
	}
}

// A preview must never execute the transport. Compare its prediction with
// the launch and receipt from an independent, explicitly requested dispatch.
func TestDoctorPreviewComparedWithDispatch(t *testing.T) {
	const device = "AFM Bridge - On-Device"
	const dictionary = "AFM Bridge JSON - Cloud"
	for _, mode := range []string{"--json", "--agent"} {
		for _, tc := range []struct {
			operation, model, wantModel, wantLaunch string
		}{
			{"text", "auto", "on-device", device + "|public.plain-text\n"},
			{"json", "auto", "cloud", dictionary + "|public.json\n"},
			{"json", "on-device", "on-device", device + "|public.plain-text\n"},
		} {
			t.Run(mode+"/"+tc.model+"/"+tc.operation, func(t *testing.T) {
				stubConfigPath(t)
				stubResolution(t, []string{device, dictionary}, true, 27)
				dir := t.TempDir()
				trace := filepath.Join(dir, "calls")
				t.Setenv("PREVIEW_TRACE", trace)
				r := runner.New()
				r.ShortcutsPath = filepath.Join(dir, "fixture")
				const script = `#!/bin/sh
printf '%s|%s\n' "$2" "$4" >> "$PREVIEW_TRACE"
printf '{"ok":true}'
`
				if err := os.WriteFile(r.ShortcutsPath, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				prediction, err := runSetupFixture(t, r, "doctor", "--model", tc.model, "--preview", tc.operation, mode)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(trace); !os.IsNotExist(err) {
					t.Fatalf("preview launched the bridge: %v", err)
				}
				args := []string{"respond", "--model", tc.model, mode, "test"}
				if tc.operation == "json" {
					args = append(args, "--format", "json")
				}
				out, _, err := runContextCommand(t, r, "", args...)
				var receipt map[string]any
				if err != nil || json.Unmarshal([]byte(out), &receipt) != nil {
					t.Fatalf("dispatch failed: %v %s", err, out)
				}
				if mode == "--agent" {
					prediction = prediction["results"].(map[string]any)
					receipt = receipt["results"].(map[string]any)
				}
				d := prediction["decision"].(map[string]any)
				calls, err := os.ReadFile(trace)
				if err != nil || string(calls) != tc.wantLaunch || d["model"] != tc.wantModel || receipt["model_used"] != d["model"] {
					t.Fatalf("decision=%v receipt=%v launches=%q err=%v", d, receipt, calls, err)
				}
			})
		}
	}
}
