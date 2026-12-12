// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/kamenxrider/hollis/internal/routeview"
	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/spf13/cobra"
)

func checkedLocalStatus(status runner.LocalStatus, err error) *runner.LocalStatus {
	if err != nil {
		return nil
	}
	return &status
}

// CLI --format json belongs to Shortcuts. Local uses --schema instead.
// Chat Completions has a different Local json_object contract.
func decideCLI(q runner.RouteRequest) runner.RouteDecision {
	if q.JSON && q.Model == runner.ModelLocal {
		return runner.RouteDecision{Evidence: runner.EvidenceUnsupported, Refused: runner.KindUnsupportedParameter}
	}
	return runner.DecideRoute(q)
}

func cliOperations(model runner.Model, bridges map[runner.Model]runner.ResolvedBridge, local *runner.LocalStatus) routeview.Operations {
	return routeview.Inspect(model, func(q runner.RouteRequest) runner.RouteDecision {
		q.Bridges, q.Local = bridges, local
		return decideCLI(q)
	})
}

func operationDescription(d routeview.Decision) string {
	if !d.Available {
		return "unavailable (" + string(d.Evidence) + ")"
	}
	if d.Output != "" {
		return string(d.Output) + " (" + string(d.Evidence) + ")"
	}
	return "available (" + string(d.Evidence) + ")"
}

const previewScope = "One fresh CLI request. Discovery and availability can change before use."

func readPreviewConfig() (config, error) {
	c, err := readSetupConfig()
	if err != nil {
		return config{}, errors.New("could not read the CLI configuration for preview")
	}
	return c, nil
}

func runRoutePreview(cmd *cobra.Command, flags *rootFlags, newRunner newRunnerFunc, operation, model string) error {
	report := map[string]any{
		"operation": operation, "scope": previewScope, "inference_tested": false,
		"context": []string{"prompt"}, "tools": []string{}, "replay": "none",
		"fallback_policy": "none",
	}
	if operation == "image-generation" {
		if cmd.Flags().Changed("model") {
			return usageErr(errors.New("image generation uses its configured image bridge and does not accept --model"))
		}
		return previewImageGeneration(cmd, flags, report)
	}

	q := runner.RouteRequest{Operation: runner.OperationText}
	builtIn := runner.ModelAuto
	switch operation {
	case "text":
	case "json":
		q.JSON = true
	case "image-input":
		q.Operation, builtIn = runner.OperationImageInput, runner.ModelCloud
		report["context"] = []string{"prompt", "image"}
	case "schema":
		q.Operation = runner.OperationSchema
		report["context"] = []string{"prompt", "schema"}
	default:
		return usageErr(errors.New("--preview requires text, json, image-input, image-generation, or schema"))
	}
	// The winner and the bridge inventory must come from the same observation.
	// An explicit Local choice does not read bridge config or list Shortcuts.
	read := sync.OnceValues(readPreviewConfig)
	selected, source, err := selectRequestModel(cmd, model, "", false, builtIn, read)
	if err != nil {
		return err
	}
	if !selected.Valid() {
		return usageErr(errors.New("invalid model for preview"))
	}
	q.Model = selected
	report["route"], report["selection_source"] = selected, source
	if selected == runner.ModelAuto && q.Operation == runner.OperationText {
		report["fallback_policy"] = "On-Device only if discovery confirms Cloud is absent before launch. No second attempt."
	}
	if selected == runner.ModelLocal {
		if !q.JSON {
			status, probeErr := probeNativeStatus(cmd.Context(), newRunner())
			q.Local = checkedLocalStatus(status, probeErr)
			if probeErr != nil {
				err = toCLIError(probeErr)
			}
		}
	} else if q.Operation != runner.OperationSchema && (q.Operation != runner.OperationImageInput || selected.SupportsImages()) {
		c, configReadErr := read()
		if configReadErr != nil {
			return configErr(configReadErr)
		}
		q.Bridges, _, err = discoverBridges(cmd.Context(), c)
	}
	d := decideCLI(q)
	if d.Available {
		// A configured, unverified primary can survive a failed listing.
		err = nil
	} else if err != nil && selected != runner.ModelLocal {
		err = transportErr(errors.New("Shortcuts discovery failed. No bridge is proven missing"))
	}
	return printPreview(cmd, flags, report, routeview.Project(d), err)
}

// Image generation uses the same fixed-style override or parameterized
// bridge as the default image generate request. No text model is involved.
func previewImageGeneration(cmd *cobra.Command, flags *rootFlags, report map[string]any) error {
	c, err := readPreviewConfig()
	if err != nil {
		return configErr(err)
	}
	const style = "animation"
	report["route"], report["style"], report["selection_source"] = "image_generation", style, "config"
	bridge, err := configuredImageBridge(c, style)
	if err != nil {
		return printPreview(cmd, flags, report, routeview.Decision{Evidence: runner.EvidenceAbsent, Refused: runner.KindUsage}, err)
	}
	report["input_protocol"] = bridge.Protocol
	d, err := imageBridgePreview(cmd.Context(), bridge.Ref)
	return printPreview(cmd, flags, report, d, err)
}

func imageBridgePreview(ctx context.Context, ref string) (routeview.Decision, error) {
	if _, err := lookPath(runner.DefaultShortcutsPath); err != nil {
		return routeview.Decision{Evidence: runner.EvidenceUnknown, Refused: runner.KindTransport}, transportErr(errors.New("Shortcuts transport not found"))
	}
	// A configured UUID may work independently of its displayed name. List
	// evidence never authenticates what a user-defined Shortcut does.
	d := routeview.Decision{Available: true, Evidence: runner.EvidenceConfigured, Source: runner.SourceConfig, Model: "image_generation", Output: "public.png"}
	names, err := listInstalledShortcuts(ctx)
	if err != nil {
		return d, nil
	}
	for _, name := range names {
		if name == ref {
			if d.Evidence == runner.EvidenceListed {
				return routeview.Decision{Evidence: runner.EvidenceAmbiguous, Refused: runner.KindUsage}, usageErr(errors.New("image bridge name is ambiguous"))
			}
			d.Evidence = runner.EvidenceListed
		}
	}
	return d, nil
}

func printPreview(cmd *cobra.Command, flags *rootFlags, report map[string]any, d routeview.Decision, err error) error {
	report["decision"] = d
	if !d.Available && err == nil {
		switch d.Evidence {
		case runner.EvidenceAbsent:
			err = notFoundErr(errors.New("no bridge for the selected operation"))
		case runner.EvidenceAmbiguous:
			err = usageErr(errors.New("resolve the duplicate bridge name before use"))
		case runner.EvidenceUnsupported:
			err = usageErr(errors.New("this route does not support the selected operation"))
		default:
			err = configErr(errors.New("the route is unavailable or could not be verified"))
		}
	}
	if flags.asJSON {
		return printRouteDiagnostic(cmd, flags, report, err)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s preview for %s (%s)\n", report["operation"], report["route"], report["selection_source"])
	if d.Available {
		fmt.Fprintf(w, "Candidate %s (%s)", d.Model, d.Evidence)
		if d.Output != "" {
			fmt.Fprintf(w, " via %s", d.Output)
		}
		fmt.Fprintln(w)
	} else {
		fmt.Fprintf(w, "No available candidate (%s)\n", d.Evidence)
	}
	if style, ok := report["style"]; ok {
		fmt.Fprintf(w, "Image style %s\n", style)
	}
	fmt.Fprintf(w, "Fallback policy: %s\nContext: %s. No history or tools. Inference not tested.\n%s\n", report["fallback_policy"], strings.Join(report["context"].([]string), ", "), previewScope)
	return err
}
