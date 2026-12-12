// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import (
	"maps"
	"slices"
	"strings"
)

// RouteOperation describes a model operation. Image generation runs through
// its own workflow and never chooses a text model.
type RouteOperation string

const (
	OperationText       RouteOperation = "text"
	OperationImageInput RouteOperation = "image_input"
	OperationSchema     RouteOperation = "schema"
)

// RouteEvidence describes discovery or a refusal. A unique displayed name
// does not prove workflow identity or successful inference.
type RouteEvidence string

const (
	EvidenceUnknown     RouteEvidence = "unknown"
	EvidenceAbsent      RouteEvidence = "absent"
	EvidenceListed      RouteEvidence = "listed"
	EvidenceConfigured  RouteEvidence = "configured-unverified"
	EvidenceUnsupported RouteEvidence = "unsupported"
	EvidenceAmbiguous   RouteEvidence = "ambiguous"
	EvidenceProhibited  RouteEvidence = "prohibited"
	EvidenceNative      RouteEvidence = "native-status"
)

// RouteRequest carries the caller's resolved policy and an observation
// snapshot. Allowed further restricts the policy. Nil leaves it intact,
// while an explicitly empty list permits no destination. ResolveBridges
// already applies each route's platform constraints to the snapshot.
type RouteRequest struct {
	Model                Model
	Operation            RouteOperation
	JSON                 bool
	Allowed              []Model
	Bridges              map[Model]ResolvedBridge
	Local                *LocalStatus
	TransportUnavailable bool
}

// RouteDecision is safe to project into diagnostics. It never contains a
// workflow reference or prompt. A candidate is not a completion receipt.
type RouteDecision struct {
	Model     Model
	Transport TransportKind
	Output    BridgeOutputKind
	Evidence  RouteEvidence
	Source    ResolutionSource
	Available bool
	Refused   Kind
	Fallback  Fallback
}

// DecideRoute chooses at most one destination before any side effects. A
// failed launch or a child diagnostic cannot enter this selection process.
func DecideRoute(q RouteRequest) RouteDecision {
	if q.Model != ModelAuto {
		return q.decide(q.Model)
	}
	if q.Operation != "" && q.Operation != OperationText {
		return RouteDecision{Model: ModelAuto, Evidence: EvidenceUnsupported, Refused: KindUnsupportedParameter}
	}
	primary := q.decide(ModelCloud)
	if primary.Evidence != EvidenceAbsent {
		return primary
	}
	alternative := q.decide(ModelOnDevice)
	if alternative.Available {
		alternative.Fallback = Fallback{Used: true, From: ModelCloud, To: ModelOnDevice, Reason: KindShortcutMissing}
	}
	return alternative
}

func (q RouteRequest) decide(m Model) RouteDecision {
	spec, ok := Spec(m)
	d := RouteDecision{Model: m, Transport: spec.Transport}
	refuse := func(e RouteEvidence, k Kind) RouteDecision {
		d.Evidence, d.Refused = e, k
		return d
	}
	if !ok {
		return refuse(EvidenceUnsupported, KindUsage)
	}
	if q.Allowed != nil && !slices.Contains(q.Allowed, m) {
		return refuse(EvidenceProhibited, KindUsage)
	}
	switch q.Operation {
	case "", OperationText:
	case OperationImageInput:
		if !spec.Capabilities.Images {
			return refuse(EvidenceUnsupported, KindUnsupportedParameter)
		}
	case OperationSchema:
		if !spec.Capabilities.Schema {
			return refuse(EvidenceUnsupported, KindUnsupportedParameter)
		}
	default:
		return refuse(EvidenceUnsupported, KindUsage)
	}
	if spec.Transport == TransportNative {
		if q.Local == nil {
			return refuse(EvidenceUnknown, KindLocalUnavailable)
		}
		if !q.Local.Available {
			return refuse(EvidenceNative, KindLocalUnavailable)
		}
		if q.Operation == OperationImageInput && requireImages(*q.Local) != nil {
			return refuse(EvidenceUnsupported, KindUnsupportedCapability)
		}
		// Native status can succeed with no measured context window, but
		// the helper refuses generation until it has a positive window.
		if q.Local.ContextSize <= 0 {
			return refuse(EvidenceUnknown, KindLocalUnavailable)
		}
		d.Available, d.Evidence = true, EvidenceNative
		return d
	}

	b, observed := q.Bridges[m]
	if b.TransportUnavailable || q.TransportUnavailable {
		return refuse(EvidenceUnknown, KindTransport)
	}
	if !observed {
		return refuse(EvidenceUnknown, KindListFailure)
	}
	if b.Unsupported {
		return refuse(EvidenceUnsupported, KindUnsupportedOS)
	}
	if spec.MinOSMajor > 0 && !b.OSKnown {
		return refuse(EvidenceUnknown, KindUnsupportedOS)
	}

	// A text override authorizes one workflow and wire type. It never
	// implicitly authorizes a different, independently named Dictionary.
	if q.JSON && !b.Configured() {
		if b.JSONAmbiguous {
			return refuse(EvidenceAmbiguous, KindUsage)
		}
		if b.JSONRef != "" {
			d.Available, d.Source, d.Evidence = true, SourceList, EvidenceListed
			d.Output = spec.JSONBridge.Output
			return d
		}
	}
	d.Source = b.Source
	if b.Ambiguous {
		return refuse(EvidenceAmbiguous, KindUsage)
	}
	if !b.Available || strings.TrimSpace(b.Ref) == "" {
		if !b.JSONDiscoveryKnown {
			return refuse(EvidenceUnknown, KindListFailure)
		}
		return refuse(EvidenceAbsent, KindShortcutMissing)
	}
	d.Available, d.Output, d.Evidence = true, BridgeOutputText, EvidenceListed
	if b.Source == SourceConfiguredUnverified {
		d.Evidence = EvidenceConfigured
	}
	return d
}

// Configured reports whether the caller chose the text workflow by reference.
func (b ResolvedBridge) Configured() bool {
	return b.Source == SourceConfig || b.Source == SourceConfiguredUnverified
}

// SetResolvedBridges installs a private snapshot before the runner is shared.
// The reference maps retain only eligible destinations. Absence, ambiguity,
// and failed discovery remain distinct even if those maps are identical.
func (r *ShortcutRunner) SetResolvedBridges(bridges map[Model]ResolvedBridge) {
	r.resolved = maps.Clone(bridges)
	r.BridgeRefs = make(map[Model]string)
	r.JSONBridgeRefs = make(map[Model]string)
	r.JSONDiscoveryKnown = false
	for m, b := range r.resolved {
		r.JSONDiscoveryKnown = b.JSONDiscoveryKnown
		q := RouteRequest{Model: m, Bridges: r.resolved}
		if DecideRoute(q).Available {
			r.BridgeRefs[m] = b.Ref
		}
		q.JSON = true
		if DecideRoute(q).Output == BridgeOutputJSON {
			r.JSONBridgeRefs[m] = b.JSONRef
		}
	}
}

// DecideShortcutRoute projects a runner's snapshot without staging input,
// launching a subprocess, or probing discovery again. False denotes a
// runner without a Shortcuts transport.
func DecideShortcutRoute(r Runner, q RouteRequest) (RouteDecision, bool) {
	transport := jsonBridgeTransport(r)
	if transport == nil {
		return RouteDecision{}, false
	}
	return transport.decideShortcut(q), true
}

func (r *ShortcutRunner) decideShortcut(q RouteRequest) RouteDecision {
	q.Bridges = r.bridgeSnapshot()
	q.TransportUnavailable = q.TransportUnavailable || strings.TrimSpace(r.ShortcutsPath) == ""
	d := DecideRoute(q)
	// Preserve the direct transport's missing-reference error for an
	// explicit tier. It is never proof of absence for the auto policy.
	if r.resolved == nil && q.Model != ModelAuto && d.Refused == KindListFailure {
		d.Refused = KindShortcutMissing
	}
	return d
}

func (r *ShortcutRunner) bridgeSnapshot() map[Model]ResolvedBridge {
	if r.resolved != nil {
		return r.resolved
	}
	// A directly assembled transport may supply both variants. An omitted
	// reference is not proof of absence without an explicit complete list.
	bridges := make(map[Model]ResolvedBridge, len(routeOrder))
	for _, m := range routeOrder {
		ref := r.BridgeRefs[m]
		// New's synthetic UUIDs have no meaning to the system executable.
		// Real discovery and configured references use the snapshot above.
		if r.ShortcutsPath == DefaultShortcutsPath && ref == CompiledUUID(m) {
			ref = ""
		}
		bridges[m] = ResolvedBridge{
			Model: m, Ref: ref, Source: SourceList, Available: ref != "",
			JSONRef: r.JSONBridgeRefs[m], JSONDiscoveryKnown: r.JSONDiscoveryKnown, OSKnown: true,
		}
	}
	return bridges
}
