// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

// Package routeview projects route decisions for discovery without disclosing
// a configured workflow name or UUID. These are candidates, never receipts.
package routeview

import "github.com/kamenxrider/hollis/internal/runner"

type Decision struct {
	Available    bool                    `json:"available"`
	Evidence     runner.RouteEvidence    `json:"evidence"`
	Source       runner.ResolutionSource `json:"source,omitempty"`
	Model        runner.Model            `json:"model,omitempty"`
	Output       runner.BridgeOutputKind `json:"output_type,omitempty"`
	FallbackFrom runner.Model            `json:"fallback_from,omitempty"`
	Refused      runner.Kind             `json:"refused,omitempty"`
}

func Project(d runner.RouteDecision) Decision {
	view := Decision{Available: d.Available, Evidence: d.Evidence, Refused: d.Refused}
	if d.Available {
		view.Model, view.Output, view.Source = d.Model, d.Output, d.Source
		if d.Fallback.Used {
			view.FallbackFrom = d.Fallback.From
		}
	}
	return view
}

type Operations struct {
	Text       Decision `json:"text"`
	JSONObject Decision `json:"json_object"`
	ImageInput Decision `json:"image_input"`
	JSONSchema Decision `json:"json_schema"`
}

// Inspect uses one caller-owned discovery snapshot for every variant.
func Inspect(model runner.Model, decide func(runner.RouteRequest) runner.RouteDecision) Operations {
	check := func(operation runner.RouteOperation, object bool) Decision {
		return Project(decide(runner.RouteRequest{Model: model, Operation: operation, JSON: object}))
	}
	return Operations{
		Text:       check(runner.OperationText, false),
		JSONObject: check(runner.OperationText, true),
		ImageInput: check(runner.OperationImageInput, false),
		JSONSchema: check(runner.OperationSchema, false),
	}
}
