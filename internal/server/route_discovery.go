// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package server

import (
	"github.com/kamenxrider/hollis/internal/routeview"
	"github.com/kamenxrider/hollis/internal/runner"
)

// The server's Available map describes text bridges. A positively resolved
// Dictionary can independently serve json_object, even on a JSON-only install.
func (s *Server) shortcutDecision(q runner.RouteRequest) (runner.RouteDecision, bool) {
	d, ok := runner.DecideShortcutRoute(s.Runner, q)
	if ok && d.Available && d.Output != runner.BridgeOutputJSON && s.Available != nil && !s.Available[string(d.Model)] {
		return runner.RouteDecision{Evidence: runner.EvidenceProhibited, Refused: runner.KindUsage}, true
	}
	return d, ok
}

func (s *Server) shortcutDiscovery() map[string]any {
	if _, ok := s.shortcutDecision(runner.RouteRequest{Model: runner.ModelAuto}); !ok {
		// Embedded runners without discovery have no snapshot to report.
		return nil
	}
	routes := make(map[runner.Model]routeview.Operations)
	for _, model := range append([]runner.Model{runner.ModelAuto}, runner.Models()...) {
		routes[model] = routeview.Inspect(model, func(q runner.RouteRequest) runner.RouteDecision {
			d, _ := s.shortcutDecision(q)
			return d
		})
	}
	return map[string]any{
		"source": "startup", "inference_tested": false,
		"refresh": "Restart hollis serve after changing bridges or configuration.",
		"routes":  routes,
	}
}
