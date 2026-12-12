// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/setup"
	"github.com/spf13/cobra"
)

// bridgeCheck carries one bridge's health. Exported fields with JSON
// tags so `doctor --json` emits real objects instead of {} — a measured
// defect when the fields were unexported.
type bridgeCheck struct {
	Model string `json:"model"`
	// UUID is the compiled placeholder reference — a synthetic identifier
	// that names no shortcut on any Mac, not necessarily what Run invokes.
	UUID string `json:"uuid"`
	// Name is the expected import name from make-bridge.py.
	Name string `json:"name"`
	// Installed reports whether an expected name was seen in
	// `shortcuts list` (or supplied by a matching config override).
	Installed bool `json:"installed"`
	Verified  bool `json:"verified"`
	// ResolvedRef is what Run actually invokes: a name or a UUID.
	ResolvedRef string `json:"resolved_ref"`
	// Source is how the ref was resolved: config, shortcuts-list, or
	// compiled-uuid.
	Source string `json:"source"`
	// Status is ok, unverified, missing, ambiguous, or unsupported.
	Status string `json:"status"`
}

// lookPath is the production executable probe. Tests replace it so doctor
// diagnostics do not depend on the host running the provider-free suite.
var lookPath = exec.LookPath

func newDoctorCmd(flags *rootFlags, newRunner newRunnerFunc) *cobra.Command {
	var model, preview string
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check transport health: shortcuts CLI, bridge shortcuts, settings",
		Example: `  hollis doctor
  hollis doctor --json
  hollis doctor --agent
  hollis doctor --preview json --model auto`,
		Args: noExtraArgs("doctor"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("preview") {
				return runRoutePreview(cmd, flags, newRunner, preview, model)
			}
			if cmd.Flags().Changed("model") {
				return runSelectedDoctor(cmd, flags, model, newRunner)
			}
			native := newRunner()
			localStatus, localErr := probeNativeStatus(cmd.Context(), native)
			nativeFacts := nativeAvailabilityFacts(native, localStatus, localErr)
			report := map[string]any{"local": localModelRow(localStatus, localErr)}
			var diagnosticErr error

			// Doctor always probes the real transport.
			r := runner.New()

			// Transport binary.
			if _, err := lookPath(r.ShortcutsPath); err != nil {
				report["shortcuts_cli"] = fmt.Sprintf("ERROR not found at %s", r.ShortcutsPath)
				diagnosticErr = transportErr(fmt.Errorf("Shortcuts transport not found at %s", r.ShortcutsPath))
			} else {
				report["shortcuts_cli"] = "ok"
			}

			// Runtime bridge resolution:
			// what each tier would invoke and whether it is usable here.
			resolved, names, resErr := resolveBridgesWithNames(cmd.Context())
			references := []string{imageSetupBridge}
			for _, spec := range runner.Specs() {
				references = append(references, spec.BridgeNames...)
				references = append(references, spec.JSONBridge.Names...)
				references = append(references, resolved[spec.ID].Ref)
			}
			if c, err := readSetupConfig(); err == nil {
				references = append(references, c.ImageBridge)
			}
			warnings := duplicateBridgeWarnings(names, references)
			var warningModels []runner.Model
			for _, spec := range runner.Specs() {
				warningModels = append(warningModels, spec.ID)
			}
			osMajor := macosMajorVersion()
			warnings = append(warnings, missingJSONBridgeWarnings(resolved, warningModels, osMajor)...)
			if len(warnings) > 0 {
				report["warnings"] = warnings
			}
			report["macos"] = macosVersion()
			report["macos_build"] = macosBuild()
			report["support"] = supportNote
			bridges := []bridgeCheck{}
			missing := false
			unverified := false
			for _, spec := range runner.Specs() {
				m := spec.ID
				rb := resolved[m]
				status := resolvedStatus(rb, osMajor)
				if rb.Ambiguous {
					status = "ambiguous"
				}
				if resErr != nil {
					status = "unverified"
					if m == runner.ModelCloudPro && osMajor > 0 && osMajor < runner.MeasuredOSMajor {
						status = "unsupported"
					}
				}
				bridges = append(bridges, bridgeCheck{
					Model:       string(m),
					UUID:        spec.CompiledUUID,
					Name:        spec.BridgeNames[0],
					Installed:   rb.ListedName != "",
					Verified:    rb.Verified,
					ResolvedRef: rb.Ref,
					Source:      string(rb.Source),
					Status:      status,
				})
				if status == "missing" {
					missing = true
				}
				if status == "unverified" {
					unverified = true
				}
			}
			report["bridges"] = bridges
			if resErr != nil {
				report["resolution"] = fmt.Sprintf("ERROR %s", resErr)
				if diagnosticErr == nil {
					diagnosticErr = resolutionCLIError(resErr)
				}
			}
			if osMajor == 0 && diagnosticErr == nil {
				diagnosticErr = configErr(errors.New("could not detect the macOS version; support status is unverified"))
			}
			if unverified && diagnosticErr == nil {
				diagnosticErr = configErr(errors.New("one or more configured bridge references are unverified"))
			}
			if missing && diagnosticErr == nil {
				diagnosticErr = notFoundErr(errors.New("one or more supported bridge shortcuts are missing"))
			}

			report["timeout_default"] = runner.DefaultTimeout.String()
			report["exit_codes"] = map[string]int{
				"success": 0, "unexpected": 1, "usage": 2, "missing": 3, "transport": 5,
				"timeout": 7, "config": 10,
			}
			report["version"] = version
			report["overview"] = true
			report["readiness"] = "not_assessed"
			report["inference_tested"] = false
			diagnostics := []map[string]any{}
			if diagnosticErr != nil {
				diagnostics = append(diagnostics, map[string]any{"code": errorCode(diagnosticErr), "message": diagnosticErr.Error()})
			}
			report["diagnostics"] = diagnostics

			if flags.asJSON {
				projected, err := projectOutput(report, flags)
				if err != nil {
					return err
				}
				data := projected.(map[string]any)
				if len(warnings) > 0 {
					data["warnings"] = warnings
				}
				// A projection must not turn a successful overview into a
				// seemingly successful selected-route readiness check.
				for _, key := range []string{"overview", "readiness", "inference_tested", "diagnostics"} {
					data[key] = report[key]
				}
				if flags.agent {
					return encodeJSON(cmd.OutOrStdout(), map[string]any{"meta": agentMeta(), "results": data})
				}
				return encodeJSON(cmd.OutOrStdout(), data)
			}

			w := cmd.OutOrStdout()
			printBridgeWarnings(w, warnings)
			fmt.Fprintf(w, "hollis doctor (version %s)\n", version)
			fmt.Fprintf(w, "  local: %s%s (availability only; inference not tested)\n", localStatusLabel(localStatus, localErr), localStatusDetail(localStatus, localErr))
			fmt.Fprintf(w, "  transport: %s\n", report["shortcuts_cli"])
			if b := report["macos_build"]; b != "" {
				fmt.Fprintf(w, "  macos: %s (%s)\n", report["macos"], b)
			} else {
				fmt.Fprintf(w, "  macos: %s\n", report["macos"])
			}
			fmt.Fprintf(w, "  support: %s\n", supportNote)
			fmt.Fprintf(w, "  timeout default: %s (ceiling 120s)\n", runner.DefaultTimeout)
			fmt.Fprintf(w, "  bridges (resolved at runtime):\n")
			for _, b := range bridges {
				indicator := "OK"
				if b.Status != "ok" {
					indicator = "MISSING"
					if b.Status == "ambiguous" {
						indicator = "AMBIGUOUS"
					} else if b.Status == "unsupported" {
						indicator = "UNSUPPORTED"
					} else if b.Status == "unverified" {
						indicator = "UNVERIFIED"
					}
				}
				// Pad the bracketed indicator so MISSING/UNSUPPORTED rows do
				// not shove the tier column out of alignment.
				fmt.Fprintf(w, "    %-11s %-10s %s (%s)\n", "["+indicator+"]", b.Model, b.ResolvedRef, b.Source)
				if b.Status == "unsupported" {
					fmt.Fprintf(w, "           %s\n", unresolvedProNote)
				}
			}
			// A MISSING row is the one doctor result that needs an action, so
			// say what the action is rather than leaving the reader to find
			// it in the README.
			if missing {
				fmt.Fprintf(w, "\n  %s\n", missingBridgeRemedy)
			}
			transport := "available"
			if report["shortcuts_cli"] != "ok" {
				transport = "missing"
			}
			next := overviewNextPlan(localReadiness(osMajor, nativeFacts, localErr), resolved, resErr, transport, osMajor, nativeFacts)
			if diagnosticErr != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), diagnosticErr)
			}
			fmt.Fprintln(w, "\nOverview only; use hollis doctor --model <route> as the readiness gate.")
			fmt.Fprintf(w, "\nNext: %s\n", doctorNextCommand(next))
			return nil
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "Check a concrete route or image. A request preview also accepts auto")
	cmd.Flags().StringVar(&preview, "preview", "", "Preview one fresh CLI request without inference: text, json, image-input, image-generation (animation), or schema")
	return cmd
}

// overviewNextPlan prefers a ready route, then the native prerequisite. Local
// that the platform can never support yields to the first Shortcut route
// that can still be fixed here.
func overviewNextPlan(local setup.Plan, resolved map[runner.Model]runner.ResolvedBridge, resErr error, transport string, osMajor int, native setup.NativeFacts) setup.Plan {
	if local.Status == "ready" {
		return local
	}
	var fallback *setup.Plan
	for _, spec := range runner.Specs() {
		p := modelReadiness(spec.ID, resolved[spec.ID], resErr, transport, osMajor, native)
		if p.Status == "ready" {
			return p
		}
		if fallback == nil && p.ReasonCode != "platform_unsupported" {
			fallback = &p
		}
	}
	if local.ReasonCode == "platform_unsupported" && fallback != nil {
		return *fallback
	}
	return local
}

const nativeRepairAction = "Repair hollis and its sibling hollis-native through the same installation source: the same formula, source revision, or matched release bundle. Do not mix versions or switch installers."
const platformRepairAction = "Use Apple Silicon with macOS 27 or later for local; Shortcut routes require a working macOS Shortcuts installation."
const shortcutsRepairAction = "Restore /usr/bin/shortcuts through your macOS installation; local is an alternative only on Apple Silicon with macOS 27 or later."

func doctorNextCommand(p setup.Plan) string {
	if p.Status == "ready" {
		if p.Route == "image" {
			return `hollis image generate "A lighthouse" --output lighthouse.png`
		}
		return fmt.Sprintf("hollis respond --model %s \"hello\"", p.Route)
	}
	switch p.ReasonCode {
	case "platform_unknown":
		return "sw_vers -productVersion"
	case "platform_unsupported":
		return platformRepairAction
	case "config_unknown":
		return "hollis config show"
	case "transport_missing":
		return shortcutsRepairAction
	case "discovery_unknown", "configured_reference_unverified":
		return "shortcuts list"
	case "model_unavailable":
		return `open -a "System Settings"`
	case "native_status_unknown", "helper_mismatch":
		return nativeRepairAction
	case "native_protocol":
		return "Inspect the native helper's malformed or incomplete status response before retrying; no version mismatch was established. " + nativeRepairAction
	case "bridge_missing":
		if p.Route == "image" {
			return "hollis config set image-bridge <name-or-uuid>"
		}
		return "hollis config set bridge " + p.Route + " <name-or-uuid>"
	case "import_pending":
		return "open -a Shortcuts"
	case "image_configuration_required":
		ref := p.Bridge.Reference
		if ref == "" {
			ref = imageSetupBridge
		}
		return "hollis config set image-bridge " + shellQuote(ref)
	default:
		return p.Message
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
