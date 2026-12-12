// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kamenxrider/hollis/internal/runner"
)

func TestHTTPStartupRouteDiscovery(t *testing.T) {
	r, trace := receiptTransport(t, `{"ok":true}`)
	r.BridgeRefs = map[runner.Model]string{runner.ModelOnDevice: "private-device-name"}
	r.JSONBridgeRefs = map[runner.Model]string{runner.ModelCloud: "private-cloud-name"}
	r.JSONDiscoveryKnown = true
	s := NewUnauthenticated(r)
	s.Available = map[string]bool{"on-device": true}
	body := goldenModelsBody(t, s)
	var got struct {
		Data      []struct{ ID string }
		Discovery struct {
			Source, Refresh string
			Routes          map[string]map[string]struct {
				Available       bool
				Model, Evidence string
				Output          string `json:"output_type"`
			}
		} `json:"shortcut_discovery"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	snapshot := got.Discovery
	if snapshot.Source != "startup" || !strings.Contains(snapshot.Refresh, "Restart") ||
		strings.Contains(string(body), "private-") || trace() != "" {
		t.Fatalf("unexpected discovery or bridge invocation: %s", body)
	}
	auto := snapshot.Routes["auto"]
	if !auto["text"].Available || auto["text"].Model != "on-device" || auto["text"].Output != "public.plain-text" ||
		!auto["json_object"].Available || auto["json_object"].Model != "cloud" || auto["json_object"].Output != "public.json" ||
		snapshot.Routes["cloud"]["text"].Available || !snapshot.Routes["cloud"]["json_object"].Available ||
		snapshot.Routes["on-device"]["image_input"].Available || auto["image_input"].Available {
		t.Fatalf("diagnostic does not describe the operation: %s", body)
	}
	for _, row := range got.Data {
		if row.ID == "cloud" {
			t.Fatalf("JSON-only route advertised for ordinary text: %s", body)
		}
	}
}

func TestHTTPDiscoveryAndAdmissionAgree(t *testing.T) {
	const cloudJSON = "AFM Bridge JSON - Cloud"
	const device = "AFM Bridge - On-Device"
	for _, tc := range []struct {
		name      string
		names     []string
		overrides map[runner.Model]string
		model     string
		wantCall  string
	}{
		{"configured text", []string{"custom", cloudJSON}, map[runner.Model]string{runner.ModelCloud: "custom"}, "cloud", "custom|public.plain-text\n"},
		{"JSON only", []string{cloudJSON}, nil, "cloud", cloudJSON + "|public.json\n"},
		{"prohibited Cloud", []string{cloudJSON}, nil, "on-device", ""},
		{"duplicate primary", []string{cloudJSON, cloudJSON, device}, nil, "auto", ""},
		{"failed list with device override", nil, map[runner.Model]string{runner.ModelOnDevice: "custom"}, "auto", ""},
		{"explicit device override", nil, map[runner.Model]string{runner.ModelOnDevice: "custom"}, "on-device", "custom|public.plain-text\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, trace := receiptTransport(t, `{"ok":true}`)
			r.SetResolvedBridges(runner.ResolveBridges(tc.names, tc.names != nil, 27, tc.overrides))
			s := NewUnauthenticated(r)
			var listing struct {
				Discovery struct {
					Routes map[string]map[string]struct {
						Available bool
						Model     string
					}
				} `json:"shortcut_discovery"`
			}
			body := goldenModelsBody(t, s)
			if err := json.Unmarshal(body, &listing); err != nil || strings.Contains(string(body), "custom") {
				t.Fatalf("snapshot: %s (%v)", body, err)
			}
			predicted := listing.Discovery.Routes[tc.model]["json_object"]
			chat := receiptEndpoints[0]
			res := post(t, s.Handler(), chat.path, `{"model":"`+tc.model+`",`+chat.body+chat.format+"}")
			if predicted.Available != (tc.wantCall != "") || trace() != tc.wantCall {
				t.Fatalf("prediction=%+v calls=%q want %q", predicted, trace(), tc.wantCall)
			}
			if !predicted.Available {
				if res.Code != 400 || !strings.Contains(res.Body.String(), "model_unavailable") {
					t.Fatalf("unavailable status=%d body=%s", res.Code, res.Body)
				}
			} else if res.Code != 200 || predicted.Model != tc.model || !strings.Contains(res.Body.String(), `"model":"`+tc.model+`"`) {
				t.Fatalf("prediction=%+v status=%d body=%s", predicted, res.Code, res.Body)
			}
		})
	}
}
