// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/subproc"
)

type bridgeResolutionError struct {
	state bool
	err   error
}

func (e *bridgeResolutionError) Error() string { return e.err.Error() }
func (e *bridgeResolutionError) Unwrap() error { return e.err }

func resolutionCLIError(err error) error {
	var resolutionErr *bridgeResolutionError
	if errors.As(err, &resolutionErr) && resolutionErr.state {
		return configErr(err)
	}
	return toCLIError(err)
}

// listInstalledShortcuts lists installed shortcut display names via the
// transport. Package var so tests stub resolution without spawning
// /usr/bin/shortcuts.
var listInstalledShortcuts = func(ctx context.Context) ([]string, error) {
	return runner.New().ListShortcuts(ctx)
}

// macosProbe runs one sw_vers field under the shared bounded lifecycle. The
// probes used to be raw exec.Command calls with no deadline at all, so a wedged
// sw_vers could block doctor and setup indefinitely; they now have their own
// deadline, their own process group, and a bounded capture.
var macosProbe = func(field string) string {
	result, err := subproc.Run(context.Background(), subproc.Spec{
		Name:      swVersPath,
		Args:      []string{field},
		Timeout:   macosProbeTimeout,
		StdoutCap: 4096,
	})
	if err != nil || result.WaitErr != nil {
		return ""
	}
	return strings.TrimSpace(string(result.Stdout))
}

// macosProbeTimeout bounds each probe independently of any caller. Variable so
// offline fixtures can shorten it.
var macosProbeTimeout = 5 * time.Second

// swVersPath is the probed binary. Variable so offline fixtures can substitute
// a stand-in for the real probe.
var swVersPath = "/usr/bin/sw_vers"

// macosVersion returns sw_vers -productVersion (e.g. "27.0"), or "" when
// unreadable. ProductVersion, not uname: this 27 machine's build string
// starts at 26.
var macosVersion = func() string {
	return macosProbe("-productVersion")
}

// macosBuild returns sw_vers -buildVersion (e.g. "26A5421a"), or "" when
// unreadable. Everything hollis measures is build-specific — the fm/PCC
// surface, the Use Model tier list, the WFLLMModel strings — so a bug report
// that names only "27.0" is missing the discriminating field.
var macosBuild = func() string {
	return macosProbe("-buildVersion")
}

// macosMajorVersion reports the macOS major version. The measured
// Zero means the OS could not be detected. Never assume the measured macOS
// 27 environment when detection fails.
var macosMajorVersion = func() int {
	v := macosVersion()
	if v == "" {
		return 0
	}
	major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil || major == 0 {
		return 0
	}
	return major
}

// bridgeOverrides extracts configured bridge overrides (tier -> name or
// UUID). Keys that are not concrete tiers are ignored so a hand-edited
// config cannot inject an "auto" bridge.
func bridgeOverrides(c config) map[runner.Model]string {
	if len(c.Bridges) == 0 {
		return nil
	}
	overrides := make(map[runner.Model]string, len(c.Bridges))
	for tier, ref := range c.Bridges {
		m := runner.Model(tier)
		if m.Valid() && m != runner.ModelAuto && m != runner.ModelLocal {
			overrides[m] = ref
		}
	}
	return overrides
}

// resolveBridges computes the runtime bridge resolution used across the
// CLI. The complete listing supplies evidence for both output variants.
// Reading configuration here must also be safe for observation-only callers.
func resolveBridges(ctx context.Context) (map[runner.Model]runner.ResolvedBridge, error) {
	resolved, _, err := resolveBridgesWithNames(ctx)
	return resolved, err
}

func resolveBridgesWithNames(ctx context.Context) (map[runner.Model]runner.ResolvedBridge, []string, error) {
	c, err := readSetupConfig()
	if err != nil {
		return nil, nil, &bridgeResolutionError{state: true, err: fmt.Errorf("load bridge config: %w", err)}
	}
	return discoverBridges(ctx, c)
}

// discoverBridges makes both variants agree with one observed configuration.
func discoverBridges(ctx context.Context, c config) (map[runner.Model]runner.ResolvedBridge, []string, error) {
	overrides := bridgeOverrides(c)
	names, listErr := listInstalledShortcuts(ctx)
	if listErr != nil {
		resolved := runner.ResolveBridges(nil, false, macosMajorVersion(), overrides)
		if _, pathErr := lookPath(runner.DefaultShortcutsPath); pathErr != nil {
			for model, bridge := range resolved {
				bridge.TransportUnavailable = true
				bridge.Available = false
				resolved[model] = bridge
			}
		}
		return resolved, nil, &bridgeResolutionError{err: listErr}
	}
	return runner.ResolveBridges(names, true, macosMajorVersion(), overrides), names, nil
}

// applyResolvedRefs points a real ShortcutRunner at the resolved bridge
// refs. Test fakes are left untouched: they intentionally abstract the
// transport away, and resolution is a transport-presence concern.
func applyResolvedRefs(r runner.Runner, resolved map[runner.Model]runner.ResolvedBridge) {
	if sr := shortcutTransport(r); sr != nil {
		sr.SetResolvedBridges(resolved)
	}
}

// checkModelAvailable is the text gate for chat, config and batch.
func checkModelAvailable(resolved map[runner.Model]runner.ResolvedBridge, m runner.Model) error {
	return checkRouteAvailable(runner.RouteRequest{Model: m, Operation: runner.OperationText, Bridges: resolved})
}

func checkRouteAvailable(q runner.RouteRequest) error {
	if q.Bridges == nil || q.Model == runner.ModelLocal {
		// Native readiness belongs to the helper. Fakes may abstract Shortcuts.
		return nil
	}
	d := runner.DecideRoute(q)
	if d.Available {
		return nil
	}
	if d.Evidence == runner.EvidenceAmbiguous {
		return usageErr(fmt.Errorf("multiple Shortcuts have the selected %s bridge name; resolve the duplicate before use", d.Model))
	}
	if q.Model == runner.ModelAuto {
		return usageErr(errors.New("auto is not available (neither cloud nor on-device bridge is installed or explicitly configured)"))
	}
	return usageErr(runner.UnavailableErr(q.Model))
}

// A failed list permits an unverified, configured primary. It can never
// establish the Cloud absence required to select the auto alternative.
func canAttemptAfterDiscoveryFailure(resolved map[runner.Model]runner.ResolvedBridge, m runner.Model) bool {
	d := runner.DecideRoute(runner.RouteRequest{Model: m, Bridges: resolved})
	return d.Available && d.Evidence == runner.EvidenceConfigured && !d.Fallback.Used
}

// availabilityMap flattens a resolution into the server's per-tier gate.
func availabilityMap(resolved map[runner.Model]runner.ResolvedBridge) map[string]bool {
	avail := make(map[string]bool, len(resolved))
	for m, rb := range resolved {
		avail[string(m)] = rb.Available
	}
	return avail
}

// requireRealRunner reports whether r is the real transport, i.e. whether
// resolution should gate and retarget it. Fake runners in tests skip all
// of it.
func requireRealRunner(r runner.Runner) bool {
	return shortcutTransport(r) != nil
}

// supportNote is the honest compatibility line shared by doctor output.
const supportNote = "macOS 27 measured; Cloud Pro is unsupported on macOS 26"

// resolveForRunner resolves bridges only when the factory hands out the
// real transport; fake runners in tests resolve to nil (no gate, no refs).
func resolveForRunner(ctx context.Context, newRunner newRunnerFunc) (map[runner.Model]runner.ResolvedBridge, error) {
	if !requireRealRunner(newRunner()) {
		return nil, nil
	}
	return resolveBridges(ctx)
}

// resolvedNewRunnerFunc wraps a runner factory so every runner it hands
// out carries the resolved bridge refs. A nil resolution is a no-op
// (fake runners in tests pass through untouched).
func resolvedNewRunnerFunc(newRunner newRunnerFunc, resolved map[runner.Model]runner.ResolvedBridge) newRunnerFunc {
	if resolved == nil {
		return newRunner
	}
	return func() runner.Runner {
		r := newRunner()
		applyResolvedRefs(r, resolved)
		return r
	}
}

// resolvedStatus renders a doctor status for one resolution.
func resolvedStatus(rb runner.ResolvedBridge, osMajor int) string {
	if rb.Verified {
		return "ok"
	}
	if rb.Model == runner.ModelCloudPro && osMajor == 0 {
		return "unverified"
	}
	if rb.Model == runner.ModelCloudPro && osMajor < runner.MeasuredOSMajor {
		return "unsupported"
	}
	if rb.Available {
		return "unverified"
	}
	return "missing"
}

// missingBridgeRemedy is the action a MISSING row calls for. Kept next to
// unresolvedProNote so doctor's wording lives in one place.
const missingBridgeRemedy = "MISSING: add that bridge (https://github.com/kamenxrider/hollis/blob/main/README.md#add-shortcuts), " +
	"or point config at one you already have:\n  hollis config set bridge <tier> <name-or-uuid>"

// unresolvedProNote is the doctor hint for Pro on pre-27 macOS.
const unresolvedProNote = "cloud-pro: unsupported on macOS 26 (untested; Use Model had no Cloud Pro)"

// shortcutTransport exposes only the Shortcuts half of the routed transport.
func shortcutTransport(r runner.Runner) *runner.ShortcutRunner {
	if sr, ok := r.(*runner.ShortcutRunner); ok {
		return sr
	}
	if routed, ok := r.(interface{ ShortcutTransport() *runner.ShortcutRunner }); ok {
		return routed.ShortcutTransport()
	}
	return nil
}

func resolveForModel(ctx context.Context, factory newRunnerFunc, model runner.Model) (map[runner.Model]runner.ResolvedBridge, error) {
	if model == runner.ModelLocal {
		return nil, nil
	}
	return resolveForRunner(ctx, factory)
}
