// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreflightMatchesShortcutDispatch(t *testing.T) {
	const cloud, device = "AFM Bridge - Cloud", "AFM Bridge - On-Device"
	const cloudJSON, deviceJSON = "AFM Bridge JSON - Cloud", "AFM Bridge JSON - On-Device"
	const custom = "Custom Workflow"
	const uuid = "11111111-2222-4333-8444-555555555555"
	cloudOverride := map[Model]string{ModelCloud: custom}
	deviceOverride := map[Model]string{ModelOnDevice: custom}
	for _, tc := range []struct {
		name      string
		policy    Model
		names     []string
		overrides map[Model]string
		json      bool
		evidence  RouteEvidence
		ref       string
		output    BridgeOutputKind
		used      Model
		fallback  bool
	}{
		{"primary", ModelAuto, []string{cloud, device}, nil, false, EvidenceListed, cloud, BridgeOutputText, ModelCloud, false},
		{"primary-text-for-json", ModelAuto, []string{cloud, deviceJSON}, nil, true, EvidenceListed, cloud, BridgeOutputText, ModelCloud, false},
		{"only-device", ModelAuto, []string{device}, nil, false, EvidenceListed, device, BridgeOutputText, ModelOnDevice, true},
		{"only-device-json", ModelAuto, []string{deviceJSON}, nil, true, EvidenceListed, deviceJSON, BridgeOutputJSON, ModelOnDevice, true},
		{"cloud-json-only-text", ModelAuto, []string{cloudJSON, device}, nil, false, EvidenceListed, device, BridgeOutputText, ModelOnDevice, true},
		{"cloud-json-only-json", ModelAuto, []string{cloudJSON, device}, nil, true, EvidenceListed, cloudJSON, BridgeOutputJSON, ModelCloud, false},
		{"explicit-missing", ModelCloud, []string{device}, nil, false, EvidenceAbsent, "", "", ModelCloud, false},
		{"explicit-json-only", ModelCloud, []string{cloudJSON}, nil, true, EvidenceListed, cloudJSON, BridgeOutputJSON, ModelCloud, false},
		{"explicit-device-only-cloud-json", ModelOnDevice, []string{cloudJSON}, nil, true, EvidenceAbsent, "", "", ModelOnDevice, false},
		{"no-bridges", ModelAuto, nil, nil, false, EvidenceAbsent, "", "", ModelOnDevice, false},
		{"duplicate-cloud", ModelAuto, []string{cloud, cloud, device}, nil, false, EvidenceAmbiguous, "", "", ModelCloud, false},
		{"duplicate-dictionary", ModelAuto, []string{cloudJSON, cloudJSON, cloud, device}, nil, true, EvidenceAmbiguous, "", "", ModelCloud, false},
		{"duplicate-text-independent-json", ModelCloud, []string{cloud, cloud, cloudJSON}, nil, true, EvidenceListed, cloudJSON, BridgeOutputJSON, ModelCloud, false},
		{"configured-duplicate", ModelAuto, []string{custom, custom, device}, cloudOverride, false, EvidenceAmbiguous, "", "", ModelCloud, false},
		{"configured-independent-json", ModelCloud, []string{custom, cloudJSON}, cloudOverride, true, EvidenceListed, custom, BridgeOutputText, ModelCloud, false},
		{"configured-uuid", ModelCloud, []string{cloudJSON}, map[Model]string{ModelCloud: uuid}, true, EvidenceConfigured, uuid, BridgeOutputText, ModelCloud, false},
		{"configured-stale", ModelCloud, []string{cloud, cloudJSON}, cloudOverride, true, EvidenceAbsent, "", "", ModelCloud, false},
		{"configured-device", ModelAuto, []string{custom}, deviceOverride, true, EvidenceListed, custom, BridgeOutputText, ModelOnDevice, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved := ResolveBridges(tc.names, true, 27, tc.overrides)
			q := RouteRequest{Model: tc.policy, Operation: OperationText, JSON: tc.json, Bridges: resolved}
			d := DecideRoute(q)
			if d.Available != (tc.ref != "") || d.Evidence != tc.evidence || d.Output != tc.output || d.Model != tc.used || d.Fallback.Used != tc.fallback {
				t.Fatalf("unexpected decision: %+v", d)
			}
			if raw, err := json.Marshal(d); err != nil || strings.Contains(string(raw), "AFM Bridge") || strings.Contains(string(raw), custom) || strings.Contains(string(raw), uuid) {
				t.Fatalf("decision contains workflow identity: %s (%v)", raw, err)
			}
			r, dir := runnerWithFake(t, "echo")
			r.SetResolvedBridges(resolved)
			clear(resolved) // The runner owns a fixed observation snapshot.
			if actual, ok := DecideShortcutRoute(r, q); !ok || actual != d {
				t.Fatalf("runner snapshot=%+v, want %+v", actual, d)
			}
			ctx := t.Context()
			if tc.json {
				ctx = WithJSONObject(ctx)
			}
			got, used, fallback, err := r.RunWithFallback(ctx, tc.policy, "fixture")
			count, readErr := os.ReadFile(filepath.Join(dir, "count.txt"))
			if !d.Available {
				var classified *Error
				if got != "" || !errors.As(err, &classified) || classified.Kind != d.Refused || fallback.Used || !os.IsNotExist(readErr) {
					t.Fatalf("refusal err=%v count=%q readErr=%v fallback=%+v", err, count, readErr, fallback)
				}
				return
			}
			if err != nil || got != "fixture" || used != d.Model || fallback != d.Fallback || string(count) != "1\n" {
				t.Fatalf("got=%q used=%s fallback=%+v err=%v count=%q", got, used, fallback, err, count)
			}
			argv, _ := os.ReadFile(filepath.Join(dir, "argv-lines.txt"))
			if !strings.HasPrefix(string(argv), "run\n"+tc.ref+"\n--output-type\n"+string(tc.output)+"\n") {
				t.Fatalf("unexpected dispatch: %s", argv)
			}
		})
	}
}

func TestFailedListNeverProvesAbsence(t *testing.T) {
	for _, jsonObject := range []bool{false, true} {
		for _, overrides := range []map[Model]string{
			nil, {ModelCloud: "chosen cloud"}, {ModelOnDevice: "chosen device"},
			{ModelCloud: "chosen cloud", ModelOnDevice: "chosen device"},
		} {
			for _, policy := range []Model{ModelAuto, ModelCloud, ModelOnDevice} {
				want := policy
				if policy == ModelAuto {
					want = ModelCloud
				}
				r, dir := runnerWithFake(t, "echo")
				r.SetResolvedBridges(ResolveBridges(nil, false, 27, overrides))
				ctx := t.Context()
				if jsonObject {
					ctx = WithJSONObject(ctx)
				}
				answer, used, fallback, err := r.RunWithFallback(ctx, policy, "fixture")
				count, readErr := os.ReadFile(filepath.Join(dir, "count.txt"))
				if fallback.Used || used != want {
					t.Fatalf("policy=%s overrides=%v json=%v used=%s fallback=%+v", policy, overrides, jsonObject, used, fallback)
				}
				if overrides[want] == "" {
					var classified *Error
					if !errors.As(err, &classified) || classified.Kind != KindListFailure || !os.IsNotExist(readErr) {
						t.Fatalf("incomplete discovery: err=%v launches=%q readErr=%v", err, count, readErr)
					}
				} else {
					argv, _ := os.ReadFile(filepath.Join(dir, "argv-lines.txt"))
					if err != nil || answer != "fixture" || string(count) != "1\n" || !strings.HasPrefix(string(argv), "run\n"+overrides[want]+"\n--output-type\npublic.plain-text\n") {
						t.Fatalf("explicit candidate: err=%v count=%q argv=%s", err, count, argv)
					}
				}
			}
		}
	}
	// A bare alternate with no discovery provenance cannot fill the gap.
	r, dir := runnerWithFake(t, "echo")
	r.BridgeRefs = map[Model]string{ModelOnDevice: "alternate"}
	_, _, fallback, err := r.RunWithFallback(t.Context(), ModelAuto, "fixture")
	if _, statErr := os.Stat(filepath.Join(dir, "count.txt")); !errors.Is(statErr, os.ErrNotExist) || err == nil || fallback.Used {
		t.Fatalf("unproven absence dispatched: err=%v stat=%v fallback=%+v", err, statErr, fallback)
	}
}

func TestDecideRouteOperationAndPolicy(t *testing.T) {
	cloudJSON := ResolveBridges([]string{"AFM Bridge JSON - Cloud"}, true, 27, nil)
	all := ResolveBridges(allNames(), true, 27, nil)
	onlyDevice := ResolveBridges([]string{"AFM Bridge - On-Device"}, true, 27, nil)
	local := &LocalStatus{Available: true, ContextSize: 4096}
	vision := &LocalStatus{Available: true, ContextSize: 4096, Capabilities: &HelperCapabilities{Images: &ImageCapability{
		Supported: true, MaxImages: 1, MaxSidePX: 1024, Formats: []string{"png", "jpeg"},
	}}}
	for _, tc := range []struct {
		name string
		req  RouteRequest
		want RouteEvidence
		kind Kind
	}{
		{"no-snapshot", RouteRequest{Model: ModelAuto}, EvidenceUnknown, KindListFailure},
		{"transport", RouteRequest{Model: ModelAuto, Bridges: all, TransportUnavailable: true}, EvidenceUnknown, KindTransport},
		{"denied-cloud", RouteRequest{Model: ModelAuto, Bridges: cloudJSON, Allowed: []Model{ModelOnDevice}, JSON: true}, EvidenceProhibited, KindUsage},
		{"denied-alternative", RouteRequest{Model: ModelAuto, Bridges: onlyDevice, Allowed: []Model{ModelCloud}}, EvidenceProhibited, KindUsage},
		{"empty-permission", RouteRequest{Model: ModelCloud, Bridges: all, Allowed: []Model{}}, EvidenceProhibited, KindUsage},
		{"unsupported-platform", RouteRequest{Model: ModelCloudPro, Bridges: ResolveBridges(allNames(), true, 26, nil)}, EvidenceUnsupported, KindUnsupportedOS},
		{"unknown-platform", RouteRequest{Model: ModelCloudPro, Bridges: ResolveBridges(allNames(), true, 0, nil)}, EvidenceUnknown, KindUnsupportedOS},
		{"image-auto", RouteRequest{Model: ModelAuto, Bridges: all, Operation: OperationImageInput}, EvidenceUnsupported, KindUnsupportedParameter},
		{"image-device", RouteRequest{Model: ModelOnDevice, Bridges: all, Operation: OperationImageInput}, EvidenceUnsupported, KindUnsupportedParameter},
		{"image-cloud", RouteRequest{Model: ModelCloud, Bridges: all, Operation: OperationImageInput}, EvidenceListed, ""},
		{"schema-cloud", RouteRequest{Model: ModelCloud, Bridges: all, Operation: OperationSchema}, EvidenceUnsupported, KindUnsupportedParameter},
		{"schema-local", RouteRequest{Model: ModelLocal, Local: local, Operation: OperationSchema}, EvidenceNative, ""},
		{"image-local", RouteRequest{Model: ModelLocal, Local: vision, Operation: OperationImageInput}, EvidenceNative, ""},
		{"image-unsupported", RouteRequest{Model: ModelLocal, Local: local, Operation: OperationImageInput}, EvidenceUnsupported, KindUnsupportedCapability},
		{"schema-unknown-window", RouteRequest{Model: ModelLocal, Local: &LocalStatus{Available: true}, Operation: OperationSchema}, EvidenceUnknown, KindLocalUnavailable},
		{"text-unknown-window", RouteRequest{Model: ModelLocal, Local: &LocalStatus{Available: true}}, EvidenceUnknown, KindLocalUnavailable},
		{"local-unavailable", RouteRequest{Model: ModelLocal, Local: &LocalStatus{}}, EvidenceNative, KindLocalUnavailable},
		{"local-unknown", RouteRequest{Model: ModelLocal}, EvidenceUnknown, KindLocalUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := DecideRoute(tc.req)
			if d.Evidence != tc.want || d.Refused != tc.kind || d.Available != (tc.kind == "") || d.Fallback.Used {
				t.Fatalf("unexpected decision: %+v", d)
			}
		})
	}
}

func TestRawSystemRunnerRequiresEvidence(t *testing.T) {
	r := New()
	for _, m := range append(Models(), ModelAuto) {
		for _, object := range []bool{false, true} {
			d, ok := DecideShortcutRoute(r, RouteRequest{Model: m, JSON: object})
			if !ok || d.Available || d.Evidence != EvidenceUnknown || d.Fallback.Used {
				t.Fatalf("compiled placeholder counted as discovery for %s, json=%v: %+v", m, object, d)
			}
		}
	}
	r.ShortcutsPath = ""
	r.SetResolvedBridges(ResolveBridges(nil, false, 27, map[Model]string{ModelCloud: "chosen"}))
	if d, _ := DecideShortcutRoute(r, RouteRequest{Model: ModelAuto}); d.Available || d.Refused != KindTransport || d.Fallback.Used {
		t.Fatalf("missing transport admitted a candidate: %+v", d)
	}
}

func TestShortcutDispatchErrorContract(t *testing.T) {
	for _, tc := range []struct {
		kind      Kind
		exit      int
		cli, http string
	}{
		{KindShortcutMissing, 3, "missing", "model_unavailable"},
		{KindShortcutFailed, 5, "shortcut_failed", "shortcut_failed"},
	} {
		c := ErrorContractFor(tc.kind)
		if c.ExitCode != tc.exit || c.MachineCode != tc.cli || c.HTTPStatus != 502 || c.HTTPCode != tc.http {
			t.Errorf("%s: wrong public mapping %+v", tc.kind, c)
		}
	}
}
