// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.
// Implements the agent contract: a machine-readable description of every
// command, its flags, result fields and stable exit codes.

package cli

import (
	"encoding/json"
	"sort"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// agentContextSchemaVersion is bumped on any breaking change to the JSON
// shape emitted by `agent-context`. Agents should check this before parsing.
const agentContextSchemaVersion = "2"

// agentContext is the structured description of this CLI consumed by AI
// agents. Agents can introspect the live CLI without parsing --help or
// reading source.
type agentContext struct {
	SchemaVersion string                `json:"schema_version"`
	CLI           agentContextCLI       `json:"cli"`
	Auth          agentContextAuth      `json:"auth"`
	Commands      []agentContextCommand `json:"commands"`
	Contracts     agentContextContracts `json:"contracts"`
	// Examples mirrors the root-help examples so an agent and a person read
	// the same command list.
	Examples []string `json:"examples"`
}

type agentContextCLI struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
}

type agentContextAuth struct {
	Mode    string   `json:"mode"`
	EnvVars []string `json:"env_vars"`
}

type agentContextContracts struct {
	ExitCodes       map[string]int `json:"exit_codes"`
	JSONSchema      string         `json:"json_schema"`
	ErrorSchema     string         `json:"error_schema"`
	ModelDefaults   string         `json:"model_defaults"`
	TimeoutDefaults string         `json:"timeout_defaults"`
	Doctor          string         `json:"doctor"`
	Fallback        string         `json:"fallback_policy"`
	Network         string         `json:"network"`
	Local           string         `json:"native_local"`
	Stdout          string         `json:"stdout"`
	Stderr          string         `json:"stderr"`
	// CommandResolution describes bare prompts without requiring help parsing.
	CommandResolution string `json:"command_resolution"`
	Models            string `json:"models"`
	EmptyChats        string `json:"empty_chats"`
}

type agentContextCommand struct {
	Name        string                `json:"name"`
	Use         string                `json:"use,omitempty"`
	Short       string                `json:"short,omitempty"`
	Annotations map[string]string     `json:"annotations,omitempty"`
	Flags       []agentContextFlag    `json:"flags,omitempty"`
	Subcommands []agentContextCommand `json:"subcommands,omitempty"`
	OutputModes []string              `json:"output_modes"`
	SideEffects []string              `json:"side_effects"`
}

type agentContextFlag struct {
	Shorthand string `json:"shorthand,omitempty"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Usage     string `json:"usage,omitempty"`
	Default   string `json:"default,omitempty"`
}

func newAgentContextCmd(rootCmd *cobra.Command, flags *rootFlags) *cobra.Command {
	var pretty bool
	cmd := &cobra.Command{
		Use:         "agent-context",
		Short:       "Emit structured JSON describing this CLI for agents",
		Annotations: map[string]string{"mcp:read-only": "true"},
		Long: `Outputs a machine-readable description of commands, flags, and transport so
agents can introspect this CLI at runtime without parsing --help or
reading source. Schema is versioned via schema_version.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := buildAgentContext(rootCmd)
			projected, err := projectOutput(ctx, flags)
			if err != nil {
				return err
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			if pretty {
				enc.SetIndent("", "  ")
			}
			return enc.Encode(projected)
		},
		Args: noExtraArgs("agent-context"),
	}
	cmd.Flags().BoolVar(&pretty, "pretty", false, "indent JSON output for human reading")
	return cmd
}

func buildAgentContext(rootCmd *cobra.Command) agentContext {
	return agentContext{
		SchemaVersion: agentContextSchemaVersion,
		CLI: agentContextCLI{
			Name: "hollis",
			Description: "Apple Intelligence (cloud, cloud-pro, on-device, chatgpt) from the " +
				"terminal, via macOS Shortcuts; explicit local through the native SDK. Persistent chats in local SQLite; local " +
				"OpenAI-compatible HTTP endpoint via serve.",
			Version: version,
		},
		Auth: agentContextAuth{
			Mode:    "local Shortcuts; optional bearer authentication for HTTP",
			EnvVars: environmentNames(),
		},
		Contracts: agentContextContracts{
			ExitCodes:         exitCodeMap(),
			JSONSchema:        "agent meta schema_version=2; data under results; --select filters declared result fields; unknown field paths are usage errors (exit 2), including for empty results",
			ErrorSchema:       "{meta:{source,schema_version},error:{code,message,exit_code}}",
			Models:            "models lists auto and every text route, including unavailable routes; default marks the configured model or auto if unset; available is transport/native availability, not inference proof; readiness, reason_code and reason describe non-generative diagnostics; configured UUIDs may be callable but unverified; --model local limits discovery to native availability; operations separates text, JSON object, image input and schema eligibility",
			EmptyChats:        "empty chats list returns [] with exit 0; agent mode wraps the array under results; no-match chats search returns the not-found error envelope (code missing) with exit 3; next-command hints appear only in human output; a failing search prints the error, then a hint: line, on stderr",
			ModelDefaults:     "positional model <tier> > explicit --model flag > HOLLIS_MODEL > config model > built-in default; text defaults to auto; with --image, saved auto behaves like unset and defaults to cloud, but explicit flag/positional/environment auto is refused; continuation retains its stored model",
			TimeoutDefaults:   "--timeout > HOLLIS_TIMEOUT > saved timeout > command default for respond, chat and image generate; durations must be greater than zero and at most 120s; batch plans and HTTP are unchanged; empty or invalid environment values are usage errors unless overridden",
			Doctor:            "plain doctor is an overview and exits 0 even when routes are unready; JSON/agent reports overview:true, readiness:not_assessed, inference_tested:false and diagnostics; doctor --model <route> is the nonzero readiness gate; --preview predicts a fresh CLI operation with its selection source and no history or tools; availability never proves inference",
			Fallback:          "auto selects cloud unless discovery confirms its bridge is absent before launch. Only then can it select on-device. After launch there is no retry or fallback, even on a rate limit",
			Network:           "HTTP defaults to loopback; remote bind requires --allow-remote plus bearer authentication and an external encrypted tunnel",
			Local:             "local is explicit and independent of Shortcuts; streaming human text and HTTP SSE only; JSON/agent and batch outputs remain complete; complete usage is Apple-measured; context overflow fails by default; respond --messages and text chat can opt into disclosed context shortening without changing stored history; --retry applies only to final Local answers before output or tool activity, never extra summary calls",
			Stdout:            "successful command output only",
			Stderr:            "human errors, hints, fallback notices and chat IDs; a single delayed waiting line on terminals only; --quiet/-q hides notes, hints and progress, never errors or answers",
			CommandResolution: "the first positional argument names the command if exact; root persistent and respond flag definitions determine which flags consume values, including --flag=value and boolean flags; only a sole positional argument is refused as a near-miss: case-insensitive edit distance 1, or edit distance 2 for command names of 7 or more characters, with an adjacent swap counting as one edit; refusal is a usage error (exit 2) with a suggestion preserving leading flags; other non-command text is a prompt routed to respond; tokens after -- are literal prompt text with no model-prefix parsing; root --help/--version retain strict argument validation; hidden __ completion commands are not reinterpreted; a lone positional - is literal prompt text, not stdin; stdin is read when no prompt is provided; --prompt-file - reads the instruction from stdin and is refused on a terminal under --no-input or --agent",
		},
		Commands: collectAgentCommands(rootCmd),
		Examples: agentExampleCommands,
	}
}

// collectAgentCommands walks the cobra tree from the given command and
// returns its direct children. Each child is recursed into if it has
// subcommands. Local and inherited flags are de-duplicated by name. Output
// is sorted by command and flag name for stable diffs.
func collectAgentCommands(c *cobra.Command) []agentContextCommand {
	children := c.Commands()
	sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })

	out := make([]agentContextCommand, 0, len(children))
	for _, sub := range children {
		entry := agentContextCommand{
			Name:        sub.Name(),
			Use:         sub.Use,
			Short:       sub.Short,
			OutputModes: commandOutputModes(sub),
			SideEffects: commandSideEffects(sub),
		}
		if len(sub.Annotations) > 0 {
			entry.Annotations = make(map[string]string, len(sub.Annotations))
			for k, v := range sub.Annotations {
				entry.Annotations[k] = v
			}
		}
		flagsByName := map[string]agentContextFlag{}
		addFlag := func(f *pflag.Flag) {
			flagsByName[f.Name] = agentContextFlag{
				Shorthand: f.Shorthand,
				Name:      f.Name,
				Type:      f.Value.Type(),
				Usage:     f.Usage,
				Default:   f.DefValue,
			}
		}
		sub.Flags().VisitAll(addFlag)
		sub.InheritedFlags().VisitAll(addFlag)
		for _, flag := range flagsByName {
			entry.Flags = append(entry.Flags, flag)
		}
		sort.Slice(entry.Flags, func(i, j int) bool {
			return entry.Flags[i].Name < entry.Flags[j].Name
		})
		if len(sub.Commands()) > 0 {
			entry.Subcommands = collectAgentCommands(sub)
		}
		out = append(out, entry)
	}
	return out
}

func commandOutputModes(command *cobra.Command) []string {
	switch command.CommandPath() {
	case "hollis agent-context":
		return []string{"json"}
	case "hollis image", "hollis batch", "hollis chats", "hollis completion", "hollis config", "hollis mcp", "hollis serve":
		return []string{"human"}
	default:
		if command.Parent() != nil && command.Parent().CommandPath() == "hollis completion" {
			return []string{"human"}
		}
		return []string{"human", "json", "agent"}
	}
}

func commandSideEffects(command *cobra.Command) []string {
	switch command.CommandPath() {
	case "hollis benchmark":
		return []string{"invokes only native Local with fixed built-in prompts: one first call plus four serial cases times --runs (1-20, default 5); one case counts tokens without generation", "runs read-only platform, hardware, load and native availability/protocol checks; ignores saved defaults and model environment variables", "does not read user prompts, write conversation state, use Shortcuts, attach tools or make network requests; Ctrl-C prints partial measurements and exits 130"}
	case "hollis respond":
		return []string{"invokes one Shortcut model run, or native helper generations for --model local (tools allow at most eight model decisions including final synthesis, with no argument repair)", "with --mcp or --mcp-server, attaches only the selected servers, executes authorized MCP tools serially and closes their sessions; --no-mcp prevents MCP configuration reads and attachment", "caller-provided --tools are never executed by Hollis; mixed runs return pending caller calls without another generation", "with --prompt-file, reads a local UTF-8 instruction file; --prompt-file - reads the instruction from stdin", "with --file, reads local UTF-8 text regardless of extension or PDFs detected by content; each PDF invokes the paired native helper for on-device extraction on every answering route, creates and removes a private staged copy, then sends extracted text to the selected route (including cloud and chatgpt); extraction is CLI-only", "with file or image input and no positional text or --prompt-file, reads the piped stdin instruction", "with --format json, --validate-schema and --expect-json read local files to check one answer without sending either file or retrying", "with --schema, reads one local JSON Schema file and runs the helper's non-generative --protocol-version probe before the request", "with --image, reads local image files and creates then removes a private temporary prompt file"}
	case "hollis image generate":
		return []string{"invokes one image-generation Shortcut through an explicit bridge or configured style with no retry or fallback", "creates and removes private prompt and PNG staging files", "writes one private PNG without overwriting an existing destination", "macOS or the chosen Shortcut may require first-run permissions or interaction; --no-input does not answer those prompts"}
	case "hollis batch plan":
		return []string{"reads local instruction and input files", "creates a private batch manifest and result directory without invoking a model"}
	case "hollis batch run", "hollis batch resume":
		return []string{"locks and updates the local batch manifest", "invokes bounded serial Shortcut model runs with the planned concrete model", "writes private result files", "creates and removes private temporary image copies"}
	case "hollis chat":
		return []string{"invokes Shortcut or native-local model runs", "auto tries Cloud first and pins the successful text route. Unresolved auto chats require chats set-route before replay", "image generation uses a separate bridge and may include prior text and a selected reference image", "with --mcp or --mcp-server on local, attaches selected servers, runs approved MCP tools and closes sessions on exit; --no-mcp prevents attachment", "writes local conversation state after successful turns, including framed MCP results only in the transcript", "explicit image generation writes a private PNG and stores a textual artifact record; pixels are not retained as model context", "optional crop/pad output processing is performed locally after image generation"}
	case "hollis chats set-route":
		return []string{"sets the future text route of an unresolved auto chat once without inference", "future turns replay stored history to this route. Remote choices require --allow-remote-replay"}
	case "hollis chats rename":
		return []string{"updates local conversation metadata"}
	case "hollis chats delete":
		return []string{"deletes one local conversation transactionally"}
	case "hollis config set", "hollis config set image-bridge", "hollis config unset":
		return []string{"updates the private local config atomically"}
	case "hollis models":
		return []string{"runs read-only native availability and Shortcuts discovery without inference; --model local skips Shortcuts discovery"}
	case "hollis doctor":
		return []string{"runs read-only native availability and Shortcuts discovery without inference; --model limits discovery to the selected route", "--preview reads configuration and availability without prompts, chat history or tool connections"}
	case "hollis setup":
		return []string{"planning changes nothing and never requests inference", "explicit --import verifies the installed bridge archive against its bundle manifest, signs private copies and opens Add Shortcut windows after confirmation; non-interactive modes require --yes", "sets the bundled image bridge only when image is selected and none is configured; never changes Apple settings"}
	case "hollis mcp add", "hollis mcp set", "hollis mcp remove", "hollis mcp deny", "hollis mcp mode":
		return []string{"writes mcp.json atomically under its lock", "never starts a server or calls a model"}
	case "hollis mcp list":
		return []string{"reads mcp.json", "never starts a server or calls a model"}
	case "hollis mcp tools":
		return []string{"starts the configured MCP server process once to list its tools, then stops it", "never runs a tool or calls a model"}
	case "hollis mcp allow":
		return []string{"starts the configured MCP server process once to read the tool's definition, then stops it", "writes mcp.json atomically under its lock", "never runs a tool or calls a model"}
	case "hollis serve":
		return []string{"opens an HTTP listener", "invokes Shortcut model runs for valid model requests"}
	case "hollis update":
		return []string{"checks GitHub for the latest stable release only when explicitly invoked, with a 10s timeout and no automatic checks or retries", "with --apply, runs brew upgrade kamenxrider/tap/hollis only for a detected Homebrew install after confirmation; non-interactive modes require --yes; never runs the installer"}
	default:
		return []string{}
	}
}
