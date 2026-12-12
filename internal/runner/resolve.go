// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import "fmt"

// MeasuredOSMajor is the macOS major version where hollis's WFLLMModel strings
// and transport rules were measured. No compiled value is availability
// evidence on a host.
const MeasuredOSMajor = 27

// CompiledUUID returns the compiled placeholder reference for a concrete route
// tier. auto and unknown IDs have no row and return empty.
func CompiledUUID(m Model) string {
	return routeSpecs[m].CompiledUUID
}

// ResolutionSource explains how a bridge reference was determined.
type ResolutionSource string

const (
	SourceConfig               ResolutionSource = "config"
	SourceList                 ResolutionSource = "shortcuts-list"
	SourceCompiled             ResolutionSource = "compiled-uuid"
	SourceConfiguredUnverified ResolutionSource = "configured-unverified"
)

// ResolvedBridge is the runtime resolution outcome for one tier.
type ResolvedBridge struct {
	// JSONRef records a unique Dictionary name, independent of permission
	// to use it. A configured text reference takes priority at dispatch.
	JSONRef string
	// Both variants come from the same complete listing. A failed list
	// leaves absence unknown, even when another route has an override.
	JSONDiscoveryKnown   bool
	Ambiguous            bool
	JSONAmbiguous        bool
	Unsupported          bool
	TransportUnavailable bool
	// Model is the tier this resolution belongs to.
	Model Model
	// Ref is the identifier to pass to `shortcuts run`: a name or a UUID.
	Ref string
	// Source records which resolution step produced Ref.
	Source ResolutionSource
	// ListedName is the bridge display name seen in `shortcuts list`,
	// empty when none matched. Name presence is a hint, not a verdict:
	// `shortcuts run <UUID>` works even after a rename.
	ListedName string
	// Available reports whether the tier should be offered and invoked.
	// It is the catalog gate for models/serve and the explicit-tier
	// usage check in respond/chat/config.
	Available bool
	// Verified means discovery positively matched the configured or standard
	// bridge name. An explicit UUID remains callable but unverified.
	Verified bool
	// OSKnown is false only when the host macOS version could not be
	// measured. Compiled placeholders never become evidence about the host.
	OSKnown bool
}

// ResolveBridges computes per-tier bridge resolution. Precedence per tier:
//
//  1. overrides[tier] from config — a UUID remains an explicit callable but
//     unverified candidate (`shortcuts run <UUID>` is measured on 27); a name is verified against the
//     installed list when that list is available, so a stale or fake
//     name marks the tier unavailable.
//  2. first bridge-name candidate match in installed — the ref is the
//     NAME, so macOS 26 does not depend on UUID-run (unmeasured there).
//  3. CompiledUUID last resort — still the Ref, so a config override or a
//     later fix has something to point at, but NOT evidence of presence.
//     The compiled values are synthetic placeholders, not captured workflow
//     IDs: a real Shortcuts UUID exists only on the Mac that generated it.
//
// listOK reports whether `shortcuts list` could run at all. When it could
// not, an explicit override remains an unverified candidate. No absence
// can be inferred from that failure. Duplicate names are ambiguous and
// cannot be invoked by name.
//
// When the listing DID work and no name matched, the tier is unavailable.
// Trusting a compiled reference because the OS generation matched made
// every fresh macOS 27 install report four healthy bridges and then fail at
// the first prompt with a bare exit 3 — doctor's own JSON carried the
// contradiction ("installed": false beside "status": "ok"). A synthetic
// placeholder makes that mistake impossible to reintroduce by accident:
// it names no installed shortcut on any host, including the development Mac.
//
// The cost of this is a renamed-away bridge on the development Mac: it
// now reports missing even though `shortcuts run <UUID>` would still
// work with the UUID the user saves from Shortcuts.app, because a rename
// and a missing bridge are indistinguishable from the listing alone. That
// case has a one-command remedy
// (`hollis config set bridge <tier> <uuid-or-new-name>`) and affects one
// machine; the false-OK affected every other machine.
//
// osMajor now gates only Cloud Pro, which cannot work below the measured
// generation no matter how it resolved (see the check below). Zero means
// "unknown": hollis does not trust the compiled placeholder as evidence about
// the host.
func ResolveBridges(installed []string, listOK bool, osMajor int, overrides map[Model]string) map[Model]ResolvedBridge {
	have := map[string]int{}
	for _, n := range installed {
		have[n]++
	}
	out := make(map[Model]ResolvedBridge, len(routeOrder))
	for _, m := range routeOrder {
		res := ResolvedBridge{
			Model:   m,
			Ref:     CompiledUUID(m),
			Source:  SourceCompiled,
			OSKnown: osMajor != 0,
		}
		res.JSONDiscoveryKnown = listOK
		if listOK && (routeSpecs[m].MinOSMajor == 0 || osMajor >= routeSpecs[m].MinOSMajor) {
			for _, name := range routeSpecs[m].JSONBridge.Names {
				if count := have[name]; count > 0 {
					res.JSONAmbiguous = count > 1
					if !res.JSONAmbiguous {
						res.JSONRef = name
					}
					break
				}
			}
		}
		// Discovery is fail-closed. A failed `shortcuts list` is a transport
		// problem, not evidence that bridges are installed; the caller keeps
		// the list error and classifies it separately.
		res.Available = false

		if override, ok := overrides[m]; ok && override != "" {
			res.Ref = override
			switch {
			case !listOK:
				// The override is user intent, but discovery cannot verify
				// it. It is therefore never reported healthy.
				res.Source = SourceConfiguredUnverified
				res.Available = true
			case looksLikeUUID(override):
				// `shortcuts list` reports names, not UUIDs. A UUID override
				// cannot be proven present or absent by listing alone.
				res.Source = SourceConfiguredUnverified
				res.Available = true
			default:
				res.Source = SourceConfig
				res.Ambiguous = have[override] > 1
				res.Available = have[override] == 1
				res.Verified = res.Available
				if have[override] > 0 {
					res.ListedName = override
				}
			}
		} else if listOK {
			for _, cand := range routeSpecs[m].BridgeNames {
				if count := have[cand]; count > 0 {
					res.Ref = cand
					res.Source = SourceList
					res.ListedName = cand
					res.Ambiguous = count > 1
					res.Available = !res.Ambiguous
					res.Verified = res.Available
					break
				}
			}
		}
		// Cloud Pro did not exist on macOS 26 (Use Model had no Pro
		// location), so no imported or configured bridge can make it work
		// there — even a matching name is a hand-made artifact. The OS gate
		// wins for Pro regardless of how it resolved.
		if minOS := routeSpecs[m].MinOSMajor; minOS > 0 && osMajor < minOS {
			res.Unsupported = osMajor != 0
			res.Available = false
			res.Verified = false
		}
		out[m] = res
	}
	return out
}

// looksLikeUUID reports whether s has the RFC 4122 8-4-4-4-12 shape.
// A UUID override cannot be checked against `shortcuts list` (which
// shows names only), so it remains an explicit, callable but unverified
// candidate. UUID invocation itself is measured on the development Mac.
func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			hex := r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
			if !hex {
				return false
			}
		}
	}
	return true
}

// UnavailableErr builds the stable usage error for an explicit tier whose
// bridge did not resolve.
func UnavailableErr(m Model) error {
	if m == ModelCloudPro {
		return fmt.Errorf("%s is not available (bridge not installed; Cloud Pro requires macOS 27)", m)
	}
	return fmt.Errorf("%s is not available (bridge not installed)", m)
}
