// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutoNeverRepeatsALaunchedRequest(t *testing.T) {
	for _, jsonObject := range []bool{false, true} {
		for _, tc := range []struct {
			mode string
			want Kind
		}{
			{"missing", KindShortcutMissing},
			{"fail-once", KindShortcutMissing},
			{"missing-input", KindShortcutFailed},
			{"rate", KindRateLimited},
			{"generic", KindShortcutFailed},
			{"sigabrt", KindSIGABRT},
			{"empty", KindNoOutput},
			{"timeout", KindTimeout},
			{"cancel", KindContextCanceled},
		} {
			wire := BridgeOutputText
			if jsonObject {
				wire = BridgeOutputJSON
			}
			t.Run(string(wire)+"/"+tc.mode, func(t *testing.T) {
				ctx := t.Context()
				mode := tc.mode
				if mode == "timeout" || mode == "cancel" {
					mode = "hang"
				}
				r, dir := runnerWithFake(t, mode)
				r.BridgeRefs = map[Model]string{ModelCloud: "primary-text", ModelOnDevice: "alternate-text"}
				r.JSONBridgeRefs = map[Model]string{ModelCloud: "primary-json", ModelOnDevice: "alternate-json"}
				if jsonObject {
					ctx = WithJSONObject(ctx)
				}
				switch tc.mode {
				case "missing-input":
					script := "#!/bin/sh\necho \"$*\" > '" + dir + "/argv.txt'\necho 1 >> '" + dir + "/count.txt'\necho 'Error: The input file could not be found' >&2\nexit 1\n"
					if err := os.WriteFile(r.ShortcutsPath, []byte(script), 0o700); err != nil {
						t.Fatal(err)
					}
				case "timeout":
					r.Timeout = 500 * time.Millisecond
				case "cancel":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					defer cancel()
					timer := time.AfterFunc(500*time.Millisecond, cancel)
					defer timer.Stop()
				}
				answer, used, fallback, err := r.RunWithFallback(ctx, ModelAuto, "fixture")
				var classified *Error
				if answer != "" || !errors.As(err, &classified) || classified.Kind != tc.want || used != ModelCloud || fallback.Used {
					t.Errorf("answer=%q used=%s fallback=%+v err=%v, want the first failure (%s)", answer, used, fallback, err, tc.want)
				}
				count, _ := os.ReadFile(filepath.Join(dir, "count.txt"))
				argv, _ := os.ReadFile(filepath.Join(dir, "argv.txt"))
				if strings.TrimSpace(string(count)) != "1" || !strings.Contains(string(argv), "run primary-") || !strings.Contains(string(argv), string(wire)) {
					t.Errorf("launch count=%q argv=%q, want only the primary on %s", count, argv, wire)
				}
			})
		}
	}
}
