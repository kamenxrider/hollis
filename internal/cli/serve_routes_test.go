// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"context"
	"testing"

	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/server"
)

func TestServeStartupRetainsOnlyUnverifiedExplicitDeviceAfterListFailure(t *testing.T) {
	stubResolution(t, nil, false, 27)
	api := server.NewUnauthenticated(runner.New())
	if err := configureServeRoutes(t.Context(), api, config{}); err == nil {
		t.Fatal("startup allowed failed discovery without any candidate")
	}
	c := config{Bridges: map[string]string{"on-device": "custom"}}
	if err := configureServeRoutes(t.Context(), api, c); err != nil {
		t.Fatal(err)
	}
	c.Bridges["cloud"] = "new override"
	listInstalledShortcuts = func(context.Context) ([]string, error) {
		t.Fatal("request rediscovered bridges")
		return nil, nil
	}
	for _, object := range []bool{false, true} {
		for _, model := range []runner.Model{runner.ModelAuto, runner.ModelOnDevice} {
			d, known := runner.DecideShortcutRoute(api.Runner, runner.RouteRequest{Model: model, JSON: object})
			if !known || d.Available != (model == runner.ModelOnDevice) || d.Fallback.Used {
				t.Fatalf("unexpected startup choice for %s: %+v", model, d)
			}
		}
	}
}
