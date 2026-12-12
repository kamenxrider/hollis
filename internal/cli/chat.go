// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kamenxrider/hollis/internal/chat"
	"github.com/kamenxrider/hollis/internal/imagegen"
	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/store"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

// openStore opens the chat database; tests substitute a temp path.
var openStore = defaultOpenStore

func defaultOpenStore() (*store.Store, error) {
	path, err := store.DefaultPath()
	if err != nil {
		return nil, err
	}
	return store.Open(path)
}

type turnResult struct {
	ModelRequested runner.Model
	PromptAdjusted bool
	Text           string
	ModelUsed      runner.Model
	FallbackReason string
	Usage          *runner.Usage
	Streamed       bool
	ToolMessages   []store.Message
	MCP            *mcpRunMetadata
	Context        *contextMetadata
}

type mcpChatSessionKey struct{}

// executeTurn builds and runs one turn, but does not persist it. Keeping the
// transport step separate lets a first chat run before a conversation row is
// visible, so failed first runs cannot leave empty conversations behind.
func executeTurn(ctx context.Context, history []store.Message, requested runner.Model, prompt string, newRunner newRunnerFunc, timeout time.Duration) (turnResult, store.RunRecord, error) {
	// Scope signal cancellation to this inference, not the interactive
	// reader waiting for the next prompt. This lets runner cleanup complete.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	// Resolve only text turns, including each new REPL turn. An image-only
	// session never needs an installed text bridge.
	r := newRunner()
	resolved, err := resolveForModel(ctx, func() runner.Runner { return r }, requested)
	if err != nil && !canAttemptAfterDiscoveryFailure(resolved, requested) {
		return turnResult{}, store.RunRecord{}, resolutionCLIError(err)
	}
	inputImages, _ := ctx.Value(inputImageTurnKey{}).(inputImageTurn)
	operation := runner.OperationText
	if len(inputImages.paths) > 0 {
		operation = runner.OperationImageInput
	}
	if err := checkRouteAvailable(runner.RouteRequest{Model: requested, Operation: operation, Bridges: resolved}); err != nil {
		return turnResult{}, store.RunRecord{}, err
	}
	if resolved != nil {
		applyResolvedRefs(r, resolved)
	}
	transcript, contextInfo, err := prepareChatContext(ctx, r, requested, history, prompt)
	if err != nil {
		return turnResult{}, store.RunRecord{}, err
	}
	if err := chat.ValidateTranscript(history, transcript); err != nil {
		return turnResult{}, store.RunRecord{}, usageErr(err)
	}
	r = retryRunnerForContext(ctx, r)
	start := time.Now()
	var fallback runner.Fallback
	var text string
	var used runner.Model
	var runErr error
	var usage *runner.Usage
	var toolMessages []store.Message
	var metadata *mcpRunMetadata
	session, _ := ctx.Value(mcpChatSessionKey{}).(*mcpSession)
	streamOut, streamed := ctx.Value(streamOutputKey{}).(io.Writer)
	streamed = streamed && requested == runner.ModelLocal && session == nil
	waiting, _ := ctx.Value(waitingContextKey{}).(waitingConfig)
	stopWaiting := waiting.start(ctx, requested, streamed)
	defer stopWaiting()
	if session != nil {
		messages := append(append([]store.Message(nil), history...), store.Message{Role: "user", Content: prompt})
		outcome, err := session.run(ctx, r, messages, nil, runner.ToolChoiceAuto)
		text, used, usage, runErr = outcome.Text, outcome.Model, outcome.Usage, err
		meta := session.metadata()
		metadata = &meta
		if runErr == nil {
			if len(outcome.Messages) < len(history)+1 {
				runErr = executionErr("native_protocol", "tool loop returned an incomplete conversation transcript")
			} else if len(outcome.Messages)+1 > chat.MaxHistoryMessages {
				runErr = usageErr(fmt.Errorf("completed turn would store %d messages; maximum is %d", len(outcome.Messages)+1, chat.MaxHistoryMessages))
			} else {
				toolMessages = append([]store.Message(nil), outcome.Messages[len(history):]...)
				toolMessages = append(toolMessages, store.Message{Role: "assistant", Content: text})
			}
		}
	} else if len(inputImages.paths) > 0 {
		if requested == runner.ModelLocal {
			completion, err := runLocalImages(ctx, r, transcript, inputImages.paths, streamed, streamOut)
			text, used, usage, runErr = completion.Text, completion.Model, completion.Usage, err
		} else if imageRunner, ok := r.(runner.ImageRunner); ok {
			text, used, runErr = imageRunner.RunWithImages(ctx, requested, transcript, inputImages.paths)
		} else {
			runErr = errors.New("configured runner does not support image input")
		}
	} else if requested == runner.ModelLocal {
		completion, err := runLocalText(ctx, r, transcript, streamed, streamOut)
		text, used, usage, runErr = completion.Text, completion.Model, completion.Usage, err
	} else if rich, ok := r.(runner.FallbackRunner); ok {
		text, used, fallback, runErr = rich.RunWithFallback(ctx, requested, transcript)
	} else {
		text, used, runErr = r.Run(ctx, requested, transcript)
		if requested == runner.ModelAuto && used != "" && used != runner.ModelCloud {
			fallback = runner.Fallback{Used: true, From: runner.ModelCloud, To: used, Reason: runner.KindTransport}
		}
	}
	durationMs := time.Since(start).Milliseconds()
	if used == "" {
		used = requested
	}
	record := store.RunRecord{
		ModelRequested: string(requested),
		ModelUsed:      string(used),
		StartedAt:      start,
		DurationMs:     durationMs,
		ExitCode:       0,
		RequestBytes:   len(transcript),
		ResponseBytes:  len(text),
	}
	if fallback.Used {
		record.FallbackReason = string(fallback.Reason)
	}
	if runErr != nil {
		record.ExitCode = -1
		record.ErrorClass = "unknown"
		var re *runner.Error
		if errors.As(runErr, &re) {
			record.ExitCode = re.ExitCode
			record.ErrorClass = string(re.Kind)
		} else if session != nil {
			record.ExitCode = ExitCode(runErr)
			record.ErrorClass = errorCode(runErr)
		}
		// Never persist prompt, response, or raw stderr. The stable class and
		// exit code are enough for private diagnostics.
		if session != nil {
			return turnResult{}, record, runErr
		}
		return turnResult{}, record, toCLIRequestError(runErr, requested, timeout)
	}
	return turnResult{
		ModelRequested: requested,
		PromptAdjusted: inputImages.adjusted,
		Text:           text,
		ModelUsed:      used,
		FallbackReason: fallbackReason(requested, used, fallback),
		Usage:          usage, Streamed: streamed,
		ToolMessages: toolMessages, MCP: metadata, Context: contextInfo,
	}, record, nil
}

// runTurnResult executes one existing-conversation turn. The timeout is applied per
// turn, rather than by the caller wrapping one context around the whole REPL.
func runTurnResult(ctx context.Context, st *store.Store, conv store.Conversation, prompt string, newRunner newRunnerFunc, timeout time.Duration) (turnResult, error) {
	return runStoredTurn(ctx, st, conv, prompt, newRunner, timeout, false)
}

func runStoredTurn(ctx context.Context, st *store.Store, conv store.Conversation, prompt string, newRunner newRunnerFunc, timeout time.Duration, localRecall bool) (turnResult, error) {
	turnCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		turnCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	unlock, err := lockChat(turnCtx, st)
	if err != nil {
		return turnResult{}, err
	}
	defer unlock()

	history, err := readChatHistory(st, conv)
	if err != nil {
		return turnResult{}, err
	}
	// The CLI always projects history. The in-process recall helper can
	// inspect local metadata, but never send it through a model transport.
	if !localRecall {
		history, err = textReplay(history, conv, prompt)
		if err != nil {
			return turnResult{}, err
		}
	}
	result, record, runErr := executeTurn(turnCtx, history, runner.Model(conv.Model), prompt, newRunner, 0)
	if runErr != nil {
		if err := recordFailedRun(st, conv.ID, record); err != nil {
			return turnResult{}, configErr(fmt.Errorf("record run diagnostics: %w", err))
		}
		return turnResult{}, runErr
	}
	messages := result.ToolMessages
	if messages == nil {
		messages = []store.Message{{Role: "user", Content: prompt, PromptAdjusted: result.PromptAdjusted}, {Role: "assistant", Content: result.Text}}
	}
	if err := st.AppendToolTurn(conv.ID, messages, record); err != nil {
		return turnResult{}, configErr(fmt.Errorf("store chat turn: %w", err))
	}
	return result, nil
}

// runTurn is the in-process recall helper. Command dispatch, including all
// injected command transports, goes through runTurnResult instead.
func runTurn(ctx context.Context, st *store.Store, conv store.Conversation, prompt string, newRunner newRunnerFunc, timeout time.Duration) (string, error) {
	r := newRunner()
	localRecall := runner.Model(conv.Model) != runner.ModelLocal && !requireRealRunner(r)
	result, err := runStoredTurn(ctx, st, conv, prompt, func() runner.Runner { return r }, timeout, localRecall)
	return result.Text, err
}

// runFirstTurn runs a new chat before creating its conversation row. Failed
// diagnostics are unattached; successful content and metadata commit in one
// store transaction.
func runFirstTurn(ctx context.Context, st *store.Store, model runner.Model, prompt string, newRunner newRunnerFunc, timeout time.Duration) (turnResult, store.Conversation, error) {
	result, record, runErr := executeTurn(ctx, nil, model, prompt, newRunner, timeout)
	if runErr != nil {
		if err := recordFailedRun(st, "", record); err != nil {
			return turnResult{}, store.Conversation{}, configErr(fmt.Errorf("record run diagnostics: %w", err))
		}
		return turnResult{}, store.Conversation{}, runErr
	}
	messages := result.ToolMessages
	if messages == nil {
		messages = []store.Message{{Role: "user", Content: prompt, PromptAdjusted: result.PromptAdjusted}, {Role: "assistant", Content: result.Text}}
	}
	conv, err := st.CreateConversationWithToolTurn(string(model), truncateTitle(prompt), messages, record)
	if err != nil {
		return turnResult{}, store.Conversation{}, configErr(fmt.Errorf("store new chat: %w", err))
	}
	return result, conv, nil
}

func recordFailedRun(st *store.Store, convID string, record store.RunRecord) error {
	if record.StartedAt.IsZero() {
		// Validation failed before a transport run began, so there is no run
		// diagnostic to persist. In particular, oversized prompts must fail
		// before Apple and must not create an empty diagnostic row.
		return nil
	}
	return st.RecordRunMetadata(convID, record)
}

func fallbackReason(requested, used runner.Model, fallback runner.Fallback) string {
	if requested == runner.ModelAuto && used != "" && used != runner.ModelCloud {
		reason := string(fallback.Reason)
		if reason == "" {
			reason = "transport"
		}
		return reason
	}
	return ""
}

func newChatCmd(flags *rootFlags, newRunner newRunnerFunc) *cobra.Command {
	return newChatCmdWithImageGenerator(flags, newRunner, nil)
}

// newChatCmdWithImageGenerator keeps the image transport injectable so package
// tests never invoke Shortcuts. Production wiring supplies imagegen.New().
func newChatCmdWithImageGenerator(flags *rootFlags, newRunner newRunnerFunc, generator imagegen.Generator) *cobra.Command {
	var (
		modelFlag      string
		stream         bool
		inputImages    []string
		keepPrompt     bool
		continueID     string
		timeout        time.Duration
		generateImage  bool
		imageStyle     string
		imageBridge    string
		imageOutput    string
		imageReference string
		outputOptions  imagegen.OutputOptions
		mcpOptions     mcpFlags
	)
	validateChatFlags := func(cmd *cobra.Command, args []string) error {
		if err := mcpOptions.validate(cmd); err != nil {
			return err
		}
		if err := validateTimeout(cmd, timeout); err != nil {
			return err
		}
		posModel, promptArgs, hasPosModel := splitModelArgs(args)
		if cmd.Flags().Changed("continue") && strings.TrimSpace(continueID) == "" {
			return usageErr(errors.New("--continue requires a conversation id"))
		}
		if generateImage && ((hasPosModel && posModel == string(runner.ModelLocal)) || (!hasPosModel && cmd.Flags().Changed("model") && modelFlag == string(runner.ModelLocal))) {
			return localImageGenerationError()
		}
		if continueID != "" && (hasPosModel || cmd.Flags().Changed("model")) {
			return usageErr(errors.New("--continue uses the conversation's stored model; do not pass --model or a positional model"))
		}
		if continueID == "" && !hasPosModel && cmd.Flags().Changed("model") && !runner.Model(modelFlag).Valid() {
			return usageErr(fmt.Errorf("unknown model %q: choose auto (default), cloud, cloud-pro, on-device, chatgpt, or local", modelFlag))
		}
		if len(promptArgs) > 0 {
			if err := chat.ValidatePrompt(strings.Join(promptArgs, " ")); err != nil {
				return usageErr(err)
			}
		}
		if err := validateChatImageFlags(cmd, chatImageOptions{
			Enabled: generateImage, Style: imageStyle, Bridge: imageBridge, Reference: imageReference,
			Output: imageOutput, Timeout: timeout, Generator: generator, OutputOptions: outputOptions,
		}); err != nil {
			return err
		}
		return nil
	}
	cmd := &cobra.Command{
		Use:   "chat [prompt]",
		Short: "Persistent chat: one-shot via argument/stdin, or interactive in a terminal",
		Long: `Persistent chat backed by local SQLite.

Apple's runs are stateless; hollis replays the stored transcript each turn to
create continuity (plan §11/§13, proven in results Test B/C/E).

With a prompt argument or piped stdin, sends exactly one turn. With no
argument and a terminal stdin, starts an interactive session; blank lines are
skipped and Ctrl-D ends it. --continue works in the interactive session too.

Use --continue <id> to extend an existing conversation on its saved route.
For a new chat, auto tries Cloud first and saves the first successful text
route. An older auto chat or an image-first auto chat needs a one-time choice
before any replay. Inspect it with hollis chats show <id>, then choose e.g.
hollis chats set-route <id> --model on-device.

--model selects the future text route. Image generation uses its own bridge
and sends prior text context plus any selected image reference. Generated
paths and checksums stay in local recall. Local does not support generation.

Use --generate-image for a one-shot image turn. In an interactive chat,
/image <prompt> generates an image when --output and either --image-style or
--image-bridge are configured. The conversation stores the PNG path, checksum,
dimensions, and style. With the upgraded parameterized bridge, image turns
reuse the latest locally recorded generated PNG by default. --image-reference
none disables this, or pass a PNG/JPEG path. Reference-guided generation can
change details; it is not exact pixel editing. Interactive outputs after the
first use -2, -3 suffixes and never overwrite existing files.
Aspect ratio and size flags crop, pad, or resize the returned PNG locally;
they do not control Image Playground's native generation canvas.`,
		Example: `  hollis chat
  hollis chat model cloud-pro "Two ideas for naming a CLI"
  hollis chat --continue <id> "And the downside?"
  printf 'question' | hollis chat --continue <id>
  hollis chat --continue <id> --generate-image --image-style illustration --output scene.png "Draw that scene"`,
		Args: validateChatFlags,
		RunE: func(cmd *cobra.Command, args []string) (runErr error) {
			var session *mcpSession
			defer func() {
				if runErr != nil && mcpOptions.enabled() {
					runErr = writeMCPFailure(cmd, flags, session, runErr, false)
				}
			}()
			timeout, err := effectiveTimeout(cmd, timeout, runner.DefaultTimeout)
			if err != nil {
				return err
			}
			invocationContext := cmd.Context()
			requestContext := invocationContext
			var cancelRequest context.CancelFunc
			if mcpOptions.enabled() {
				var stop context.CancelFunc
				invocationContext, stop = signal.NotifyContext(invocationContext, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
				defer stop()
				requestContext, cancelRequest = context.WithTimeout(invocationContext, timeout)
				defer cancelRequest()
			}
			posModel, promptArgs, hasPosModel := splitModelArgs(args)
			if continueID != "" && (hasPosModel || cmd.Flags().Changed("model")) {
				return usageErr(errors.New("--continue uses the conversation's stored model; do not pass --model or a positional model"))
			}
			var m runner.Model
			if continueID == "" {
				m, err = effectiveModel(cmd, modelFlag, posModel, hasPosModel)
				if err != nil {
					return err
				}
				if generateImage && m == runner.ModelLocal {
					return localImageGenerationError()
				}
				if !m.Valid() {
					return usageErr(fmt.Errorf("unknown model %q: choose auto (default), cloud, cloud-pro, on-device, chatgpt, or local", m))
				}
			}

			var conv store.Conversation
			selectedModel := m
			var st *store.Store
			if continueID != "" {
				// An unresolved chat must not wait on stdin or touch an attachment.
				st, err = openStore()
				if err != nil {
					return configErr(err)
				}
				defer st.Close()
				conv, err = st.GetConversation(continueID)
				if err != nil {
					return notFoundErr(err)
				}
				if err := requireChatRoute(conv); err != nil {
					return err
				}
				selectedModel = runner.Model(conv.Model)
			}

			// Read and validate the prompt BEFORE creating a new chat, so an
			// empty prompt never leaves a 0-message conversation behind
			// (a measured defect: the conversation used to be created first).
			var prompt string
			interactive := false
			switch {
			case len(promptArgs) > 0:
				prompt = strings.Join(promptArgs, " ")
			case interactiveStdin() && !flags.noInput:
				interactive = true
			case flags.noInput && interactiveStdin():
				// --no-input never waits on a terminal (measured: it would
				// otherwise block on stdin forever).
				return usageErr(errors.New("no prompt provided: pass an argument or pipe stdin (refusing to wait on a terminal in --no-input mode)"))
			default:
				b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), chat.MaxRenderedPromptBytes+1))
				if err != nil {
					return usageErr(fmt.Errorf("read prompt from stdin: %w", err))
				}
				prompt = string(b)
			}
			if !interactive && strings.TrimSpace(prompt) == "" {
				return usageErr(errors.New("empty prompt: give a prompt as an argument or pipe it via stdin"))
			}
			imageTimeout, err := effectiveTimeout(cmd, timeout, imagegen.MaxTimeout)
			if err != nil {
				return err
			}
			imageOptions := chatImageOptions{
				Enabled: generateImage, Style: imageStyle, Bridge: imageBridge, Reference: imageReference,
				Output: imageOutput, Timeout: imageTimeout, Generator: generator, OutputOptions: outputOptions,
			}
			if err := validateChatImageFlags(cmd, imageOptions); err != nil {
				return err
			}
			if interactive && generateImage {
				return usageErr(errors.New("--generate-image requires a prompt argument or piped stdin; in an interactive chat use /image <prompt>"))
			}
			if !interactive && !generateImage && chatImageFlagsChanged(cmd) {
				return usageErr(errors.New("image flags on a one-shot chat require --generate-image"))
			}

			if st == nil {
				st, err = openStore()
				if err != nil {
					return configErr(err)
				}
				defer st.Close()
			}
			if mcpOptions.enabled() && selectedModel != runner.ModelLocal {
				return usageErr(errors.New("MCP tools require model local"))
			}
			if err := validateContextModel(requestContext, selectedModel); err != nil {
				return err
			}
			if len(inputImages) > 0 {
				if interactive || generateImage || mcpOptions.enabled() {
					return usageErr(errors.New("--image requires a one-shot text chat without image generation or MCP"))
				}
				if err := preflightChatAttachment(requestContext, st, conv, timeout); err != nil {
					return err
				}
				if err := runner.ValidateImageRequest(selectedModel, prompt, inputImages); err != nil {
					return toCLIError(err)
				}
				var adjusted bool
				prompt, adjusted = adjustImagePrompt(cmd, flags, prompt, len(inputImages), keepPrompt)
				requestContext = context.WithValue(requestContext, inputImageTurnKey{}, inputImageTurn{paths: inputImages, adjusted: adjusted})
			}
			streaming := false
			if !mcpOptions.enabled() {
				streaming, err = selectStreaming(cmd, flags, selectedModel, stream)
				if err != nil {
					return err
				}
			}
			if interactive && flags.asJSON {
				return usageErr(errors.New("JSON and agent chat require a prompt argument or piped stdin"))
			}
			if selectedModel == runner.ModelLocal && generateImage {
				return localImageGenerationError()
			}
			notes := cmd.ErrOrStderr()
			if flags.quiet || flags.asJSON {
				notes = io.Discard
			}
			imageOptions.Notes = notes
			if generateImage {
				resolved, err := resolveImageBridgeRequest(imageStyle, imageBridge)
				if err != nil {
					return err
				}
				imageOptions.ResolvedBridge = resolved.Ref
				imageOptions.ResolvedStyle = resolved.Style
				if continueID != "" {
					result, err := runChatImageTurn(cmd.Context(), st, conv, prompt, imageOptions)
					if err != nil {
						return err
					}
					return writeChatImageResult(cmd, result, conv, flags)
				}
				result, conv, err := runFirstChatImageTurn(cmd.Context(), st, m, prompt, imageOptions)
				if err != nil {
					return err
				}
				return writeChatImageResult(cmd, result, conv, flags)
			}

			turnContext := requestContext
			turnContext = context.WithValue(turnContext, waitingContextKey{}, waitingForCommand(cmd, flags))
			if mcpOptions.enabled() {
				if err := preflightChatAttachment(requestContext, st, conv, timeout); err != nil {
					return err
				}
				session, err = mcpOptions.attach(requestContext, cmd, flags, nil)
				if err != nil {
					return err
				}
				defer session.Close()
				if err := requestContext.Err(); err != nil {
					if errors.Is(err, context.DeadlineExceeded) {
						return timeoutErr(err)
					}
					return transportErr(err)
				}
				if interactive {
					// Attachment has a bounded startup phase, but idle time must
					// not consume any subsequent REPL turn's deadline.
					cancelRequest()
					turnContext = invocationContext
				}
				stopClose := context.AfterFunc(turnContext, session.Close)
				defer stopClose()
				turnContext = context.WithValue(turnContext, mcpChatSessionKey{}, session)
			}
			if streaming {
				turnContext = context.WithValue(turnContext, streamOutputKey{}, cmd.OutOrStdout())
			}

			if interactive {
				return runInteractiveChatWithImages(turnContext, st, string(selectedModel), continueID, newRunner, timeout, imageOptions, cmd.InOrStdin(), cmd.OutOrStdout(), notes)
			}
			if continueID != "" {
				result, err := runTurnResult(turnContext, st, conv, prompt, newRunner, timeout)
				if err != nil {
					return err
				}
				if flags.asJSON {
					return printChatJSON(cmd, result, conv, flags)
				}
				writeChatHuman(cmd, result, conv)
				return nil
			}
			if m == runner.ModelAuto {
				fmt.Fprintln(notes, autoChatNotice)
			}
			result, conv, err := runFirstTurn(turnContext, st, m, prompt, newRunner, timeout)
			if err != nil {
				return err
			}
			if flags.asJSON {
				return printChatJSON(cmd, result, conv, flags)
			}
			writeChatHuman(cmd, result, conv)
			return nil
		},
	}
	cmd.Flags().BoolVar(&stream, "stream", false, "Stream native-local human text (default on terminals); --stream=false waits for completion")
	cmd.Flags().StringArrayVar(&inputImages, "image", nil, "Attach an input PNG/JPEG to this one-shot text chat turn; use an explicit image-capable model")
	cmd.Flags().BoolVar(&keepPrompt, "keep-prompt", false, "Send original one-image wording without a singular rewrite")
	cmd.Flags().StringVarP(&modelFlag, "model", "m", string(runner.ModelAuto), "Future text route for a new chat: auto (Cloud first, pins first text success), cloud, cloud-pro, on-device, chatgpt, or local")
	cmd.Flags().StringVar(&continueID, "continue", "", "Continue an existing conversation by id")
	cmd.Flags().DurationVar(&timeout, "timeout", runner.DefaultTimeout, "Per-turn timeout (default 30s, ceiling 120s)")
	cmd.Flags().BoolVar(&generateImage, "generate-image", false, "Generate an image as this chat turn instead of calling the text model")
	cmd.Flags().StringVar(&imageReference, "image-reference", "auto", "Reuse latest generated image (auto), disable (none), or use a local PNG/JPEG path")
	cmd.Flags().StringVar(&imageStyle, "image-style", "", "Configured fixed-style image bridge: any, animation, genmoji, illustration, sketch, or chatgpt")
	cmd.Flags().StringVar(&imageBridge, "image-bridge", "", "Explicit image bridge reference; cannot be combined with --image-style")
	cmd.Flags().StringVar(&imageOutput, "output", "", "PNG destination for an image turn; existing files are never replaced")
	cmd.Flags().StringVar(&outputOptions.AspectRatio, "aspect-ratio", "", "Output ratio W:H; requires --fit crop|pad (local processing, not a model setting)")
	cmd.Flags().StringVar(&outputOptions.Size, "size", "", "Output size WIDTHxHEIGHT; requires --fit crop|pad, mutually exclusive with --aspect-ratio")
	cmd.Flags().StringVar(&outputOptions.Fit, "fit", "", "Explicit output processing: crop or pad; requires --aspect-ratio or --size")
	mcpOptions.addTo(cmd)
	flags.checkFlagsBeforeHelp(cmd, validateChatFlags)
	installContextFlags(cmd, flags)
	addLocalRetry(cmd, flags)
	return cmd
}

// runInteractiveChat runs the plan §18 REPL: "> " prompts, "< " responses,
// Ctrl-D ends the session. Blank lines are skipped, not treated as an exit —
// an accidental Enter should not discard a session.
//
// continueID, when set, resumes that conversation instead of starting a new
// one. It used to be ignored here: `hollis chat --continue <id>` at a
// terminal silently opened a fresh conversation, so the flag looked like it
// worked and quietly lost the thread the user asked for.
func runInteractiveChat(ctx context.Context, st *store.Store, model, continueID string, newRunner newRunnerFunc, timeout time.Duration, in io.Reader, out, errOut io.Writer) error {
	return runInteractiveChatWithImages(ctx, st, model, continueID, newRunner, timeout, chatImageOptions{}, in, out, errOut)
}

func runInteractiveChatWithImages(ctx context.Context, st *store.Store, model, continueID string, newRunner newRunnerFunc, timeout time.Duration, imageOptions chatImageOptions, in io.Reader, out, errOut io.Writer) error {
	var conv store.Conversation
	var err error
	if continueID != "" {
		if conv, err = st.GetConversation(continueID); err != nil {
			return notFoundErr(err)
		}
		if err := requireChatRoute(conv); err != nil {
			return err
		}
		if model != "" && model != conv.Model {
			return usageErr(errors.New("the text route changed while opening this chat. Review it before continuing"))
		}
		fmt.Fprintf(errOut, "Continuing · %s · %s\n", conv.Model, conv.ID)
	} else {
		fmt.Fprintf(errOut, "New chat · %s\n", model)
		if model == string(runner.ModelAuto) {
			fmt.Fprintln(errOut, autoChatNotice)
		}
	}
	fmt.Fprintln(errOut, "Type help or /help for commands; Ctrl-D leaves.")

	// bufio.Reader, not Scanner: Scanner caps a line at 64KB and reports the
	// overflow as EOF, so pasting a long prompt silently ended the session.
	rd := bufio.NewReader(in)
	imageOutputBase := imageOptions.Output
	imageTurns := 0
	for {
		fmt.Fprint(out, "> ")
		var raw string
		var readErr error
		if session, _ := ctx.Value(mcpChatSessionKey{}).(*mcpSession); session != nil {
			raw, readErr = readMCPPromptLine(ctx, rd, in, chat.MaxRenderedPromptBytes)
		} else {
			raw, readErr = readBoundedPromptLine(rd, chat.MaxRenderedPromptBytes)
		}
		if errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded) {
			return transportErr(errors.New("MCP chat was interrupted; no pending call was retried"))
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return usageErr(readErr)
		}
		if line := strings.TrimSpace(raw); line != "" {
			switch replCommand(line, errOut) {
			case replLeave:
				return nil
			case replHandled:
				if readErr != nil {
					return nil
				}
				continue
			}
			if imagePrompt, isImage := parseInteractiveImagePrompt(line); isImage {
				if session, _ := ctx.Value(mcpChatSessionKey{}).(*mcpSession); session != nil {
					return usageErr(errors.New("MCP tools cannot be combined with image generation"))
				}
				if model == string(runner.ModelLocal) || conv.Model == string(runner.ModelLocal) {
					return localImageGenerationError()
				}
				if imagePrompt == "" {
					return usageErr(errors.New("interactive /image requires a prompt"))
				}
				if strings.TrimSpace(imageOptions.Output) == "" {
					return usageErr(errors.New("interactive /image requires chat --output and an image bridge or configured image style"))
				}
				resolved, resolveErr := resolveImageBridgeRequest(imageOptions.Style, imageOptions.Bridge)
				if resolveErr != nil {
					return resolveErr
				}
				imageOptions.Enabled = true
				imageOptions.Notes = errOut
				imageOptions.ResolvedBridge = resolved.Ref
				imageOptions.ResolvedStyle = resolved.Style
				if imageTurns > 0 {
					ext := filepath.Ext(imageOutputBase)
					imageOptions.Output = strings.TrimSuffix(imageOutputBase, ext) + fmt.Sprintf("-%d", imageTurns+1) + ext
				}
				var imageResult chatImageResult
				if conv.ID == "" {
					imageResult, conv, err = runFirstChatImageTurn(ctx, st, runner.Model(model), imagePrompt, imageOptions)
					if err == nil {
						fmt.Fprintf(errOut, "conversation_id: %s\n", conv.ID)
						writeFutureChatRoute(errOut, conv)
					}
				} else {
					imageResult, err = runChatImageTurn(ctx, st, conv, imagePrompt, imageOptions)
				}
				if err != nil {
					return err
				}
				imageTurns++
				fmt.Fprintf(out, "< Saved PNG to %s\n", humanTerminalText(out, imageResult.Published.Path))
				if readErr != nil {
					return nil
				}
				continue
			}
			var result turnResult
			turnCtx := ctx
			if streamOut, ok := ctx.Value(streamOutputKey{}).(io.Writer); ok {
				turnCtx = context.WithValue(ctx, streamOutputKey{}, &prefixedWriter{out: streamOut, prefix: "< "})
			}
			if conv.ID == "" {
				result, conv, err = runFirstTurn(turnCtx, st, runner.Model(model), line, newRunner, timeout)
				if err == nil {
					fmt.Fprintf(errOut, "conversation_id: %s\n", conv.ID)
				}
			} else {
				result, err = runTurnResult(turnCtx, st, conv, line, newRunner, timeout)
			}
			if err != nil {
				return err
			}
			if result.FallbackReason != "" {
				fmt.Fprintf(errOut, "hollis: fallback %s: answered with %s\n", result.FallbackReason, result.ModelUsed)
			}
			if result.Streamed {
				if !strings.HasSuffix(result.Text, "\n") {
					fmt.Fprintln(out)
				}
			} else {
				fmt.Fprintln(out, "<", humanTerminalText(out, result.Text))
			}
		}
		if readErr != nil {
			// EOF (Ctrl-D). Any trailing line without a newline was just
			// handled above, so it is safe to stop here.
			return nil
		}
	}
}

// replAction is how the interactive loop treats one typed line.
type replAction int

const (
	// replPrompt sends the line to the model, the default for anything that is
	// not a recognized command.
	replPrompt replAction = iota
	// replHandled ran the line as a command and stays in the session.
	replHandled
	// replLeave ends the session with success, like Ctrl-D.
	replLeave
)

// replCommand recognizes the word and slash commands the REPL owns. Commands are
// matched exactly after case folding, so ordinary text such as "/imageology" or
// "help me" still goes to the model.
func replCommand(line string, errOut io.Writer) replAction {
	switch strings.ToLower(line) {
	case "quit", "exit", "/quit", "/exit":
		return replLeave
	case "help", "/help":
		fmt.Fprintln(errOut, replHelp)
		return replHandled
	}
	return replPrompt
}

func readBoundedPromptLine(rd *bufio.Reader, limit int) (string, error) {
	var line strings.Builder
	for {
		fragment, err := rd.ReadSlice('\n')
		if line.Len()+len(fragment) > limit {
			return "", fmt.Errorf("prompt line exceeds %d bytes", limit)
		}
		line.Write(fragment)
		switch {
		case err == nil:
			return strings.TrimSuffix(line.String(), "\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return line.String(), io.EOF
		default:
			return "", fmt.Errorf("read prompt: %w", err)
		}
	}
}

// While idle, an MCP REPL must still close and exit on signal cancellation.
// Poll only real terminal/pipe descriptors; ordinary in-memory readers stay synchronous.
func readMCPPromptLine(ctx context.Context, rd *bufio.Reader, in io.Reader, limit int) (string, error) {
	file, ok := in.(*os.File)
	if !ok {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return readBoundedPromptLine(rd, limit)
	}
	var line strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if rd.Buffered() == 0 {
			ready, err := waitReadable(file, 100*time.Millisecond)
			if err != nil {
				return "", err
			}
			if !ready {
				continue
			}
		}
		b, err := rd.ReadByte()
		if err != nil {
			return line.String(), err
		}
		if line.Len()+1 > limit {
			return "", fmt.Errorf("prompt line exceeds %d bytes", limit)
		}
		if b == '\n' {
			return line.String(), nil
		}
		line.WriteByte(b)
	}
}

func printChatJSON(cmd *cobra.Command, result turnResult, conv store.Conversation, flags *rootFlags) error {
	data := map[string]any{
		"conversation_id": conv.ID,
		"model_requested": result.ModelRequested,
		"model_used":      result.ModelUsed,
		"response":        result.Text,
	}
	addRetryAttempts(cmd.Context(), data)
	if result.Context != nil {
		data["context"] = result.Context
	}
	if result.PromptAdjusted {
		data["prompt_adjusted"] = true
	}
	if result.Usage != nil {
		data["usage"] = result.Usage
	}
	if result.FallbackReason != "" {
		data["fallback_reason"] = result.FallbackReason
	}
	if result.MCP != nil {
		result.MCP.addTo(data)
	}
	return printContextJSON(cmd.OutOrStdout(), data, flags)
}

func writeChatHuman(cmd *cobra.Command, result turnResult, conv store.Conversation) {
	quiet, _ := cmd.Flags().GetBool("quiet")
	if !quiet && result.FallbackReason != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "hollis: fallback %s: answered with %s\n", result.FallbackReason, result.ModelUsed)
	}
	if !quiet {
		fmt.Fprintf(cmd.ErrOrStderr(), "conversation_id: %s\n", conv.ID)
	}
	text := humanTerminalText(cmd.OutOrStdout(), result.Text)
	if !result.Streamed {
		fmt.Fprint(cmd.OutOrStdout(), text)
	}
	if !strings.HasSuffix(result.Text, "\n") {
		fmt.Fprintln(cmd.OutOrStdout())
	}
}

func newChatsCmd(flags *rootFlags, _ newRunnerFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chats",
		Short: "Inspect and manage persistent chats (list, search, show, rename, set-route, delete)",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return nil
			}
			return unknownSubcommandError(cmd, args[0])
		},
		// Unknown subcommands are a usage error for agents, not help + exit 0.
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				if flags.asJSON {
					return usageErr(errors.New("chats requires a subcommand in JSON or agent mode"))
				}
				return cmd.Help()
			}
			return unknownSubcommandError(cmd, args[0])
		},
	}
	cmd.AddCommand(newChatsListCmd(flags))
	cmd.AddCommand(newChatsSearchCmd(flags))
	cmd.AddCommand(newChatsShowCmd(flags))
	cmd.AddCommand(newChatsRenameCmd(flags))
	cmd.AddCommand(newChatsSetRouteCmd(flags))
	cmd.AddCommand(newChatsDeleteCmd(flags))
	return cmd
}

func newChatsSearchCmd(flags *rootFlags) *cobra.Command {
	var (
		modelFilter string
		limit       int
	)
	cmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Full-text search chat messages and titles (FTS5)",
		Long: `Full-text search over stored chats (SQLite FTS5).

The whole query is one phrase: no operators, embedded quotes are escaped,
and hyphenated tokens like VANTA-ORBIT match verbatim. Message bodies and
conversation titles are searched; archived conversations are skipped.

Exit codes: 0 hits, 2 empty query, 3 no matches.`,
		Example: `  hollis chats search VANTA-ORBIT
  hollis chats search --model cloud-pro "gateway design"
  hollis chats search --json --limit 5 heating`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) < 1 {
				return usageErr(errors.New("chats search requires a query"))
			}
			if strings.TrimSpace(strings.Join(args, " ")) == "" {
				return usageErr(errors.New("empty search query"))
			}
			if modelFilter != "" && !runner.Model(modelFilter).Valid() {
				return usageErr(fmt.Errorf("unknown model %q: choose auto, cloud, cloud-pro, on-device, chatgpt, or local", modelFilter))
			}
			if limit < 1 {
				return usageErr(fmt.Errorf("invalid --limit %d: must be at least 1", limit))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.Join(args, " ")
			if strings.TrimSpace(query) == "" {
				return usageErr(errors.New("empty search query"))
			}
			if modelFilter != "" && !runner.Model(modelFilter).Valid() {
				return usageErr(fmt.Errorf("unknown model %q: choose auto, cloud, cloud-pro, on-device, chatgpt, or local", modelFilter))
			}
			if limit < 1 {
				return usageErr(fmt.Errorf("invalid --limit %d: must be at least 1", limit))
			}
			st, err := openStore()
			if err != nil {
				return configErr(err)
			}
			defer st.Close()
			matches, err := st.Search(query, modelFilter, limit)
			if err != nil {
				return configErr(err)
			}
			if len(matches) == 0 {
				if flags.asJSON || flags.quiet {
					return notFoundErr(fmt.Errorf("no chats match %q", query))
				}
				return notFoundErr(fmt.Errorf("no chats match %q\nhint: run 'hollis chats list' to see stored chats", query))
			}
			if flags.asJSON {
				rows := make([]map[string]any, 0, len(matches))
				for _, m := range matches {
					hits := make([]map[string]any, 0, len(m.Hits))
					for _, h := range m.Hits {
						hits = append(hits, map[string]any{"seq": h.Seq, "role": h.Role, "snippet": h.Snippet})
					}
					rows = append(rows, map[string]any{
						"id": m.ID, "title": m.Title, "model": m.Model,
						"updated_at": m.UpdatedAt, "hits": hits,
					})
				}
				return printJSONArrayFilteredTo(cmd.OutOrStdout(), rows, flags)
			}
			w := cmd.OutOrStdout()
			tableRows := make([][]string, 0, len(matches))
			for _, m := range matches {
				line := m.Title
				if len(m.Hits) > 0 {
					line = strings.ReplaceAll(m.Hits[0].Snippet, "\n", " ")
				}
				tableRows = append(tableRows, []string{m.ID, m.Model, shortTS(m.UpdatedAt), humanTerminalText(w, line)})
			}
			printTable(w, []string{"ID", "MODEL", "UPDATED", "TITLE / SNIPPET"}, tableRows)
			return nil
		},
	}
	cmd.Flags().StringVar(&modelFilter, "model", "", "Only chats on this model tier: auto, cloud, cloud-pro, on-device, chatgpt, or local")
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum conversations to show")
	return cmd
}

// shortTS renders an RFC3339 timestamp as compact yyyy-mm-ddThh:mmZ for
// table display; unparsable values pass through unchanged.
func shortTS(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ts
	}
	return t.UTC().Format("2006-01-02T15:04Z")
}

func newChatsListCmd(flags *rootFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List persistent chats (newest first)",
		Args:  cobra.NoArgs,
		Example: `  hollis chats list
  hollis chats list --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := openStore()
			if err != nil {
				return configErr(err)
			}
			defer st.Close()
			convs, err := st.ListConversations(true)
			if err != nil {
				return configErr(err)
			}
			rows := make([]map[string]any, 0, len(convs))
			for _, c := range convs {
				rows = append(rows, map[string]any{
					"id":         c.ID,
					"title":      c.Title,
					"model":      c.Model,
					"messages":   c.Messages,
					"created_at": c.CreatedAt,
					"updated_at": c.UpdatedAt,
					"archived":   c.Archived,
				})
			}
			if flags.asJSON {
				return printJSONArrayFilteredTo(cmd.OutOrStdout(), rows, flags)
			}
			w := cmd.OutOrStdout()
			if len(convs) == 0 {
				fmt.Fprintln(w, `No chats yet. Run: hollis chat "hello"`)
				return nil
			}
			tableRows := make([][]string, 0, len(convs))
			for _, c := range convs {
				tableRows = append(tableRows, []string{c.ID, strconv.Itoa(c.Messages), c.Model, humanTerminalText(w, c.Title)})
			}
			printTable(w, []string{"ID", "MESSAGES", "MODEL", "TITLE"}, tableRows)
			return nil
		},
	}
}

func newChatsShowCmd(flags *rootFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Print one conversation: metadata plus every message",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := openStore()
			if err != nil {
				return configErr(err)
			}
			defer st.Close()
			conv, err := st.GetConversation(args[0])
			if err != nil {
				return notFoundErr(err)
			}
			msgs, err := st.Messages(conv.ID)
			if err != nil {
				return configErr(err)
			}
			if flags.asJSON {
				rows := make([]map[string]any, 0, len(msgs))
				for _, m := range msgs {
					row := map[string]any{
						"seq": m.Seq, "role": m.Role, "content": m.Content,
					}
					if m.PromptAdjusted {
						row["prompt_adjusted"] = true
					}
					rows = append(rows, row)
				}
				return printJSONFilteredTo(cmd.OutOrStdout(), map[string]any{
					"id": conv.ID, "title": conv.Title, "model": conv.Model,
					"created_at": conv.CreatedAt, "updated_at": conv.UpdatedAt,
					"messages": rows,
				}, flags)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "id: %s\nmodel: %s\ntitle: %s\n", conv.ID, conv.Model, humanTerminalText(w, conv.Title))
			fmt.Fprintf(w, "created: %s  updated: %s\n", conv.CreatedAt, conv.UpdatedAt)
			for _, m := range msgs {
				fmt.Fprintf(w, "\n%s:\n%s\n", strings.ToUpper(m.Role), humanTerminalText(w, m.Content))
			}
			return nil
		},
	}
}

func newChatsRenameCmd(flags *rootFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <id> <title>",
		Short: "Rename a conversation",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) < 2 {
				return usageErr(errors.New("usage: hollis chats rename <id> <title>"))
			}
			if strings.TrimSpace(strings.Join(args[1:], " ")) == "" {
				return usageErr(errors.New("conversation title must not be empty"))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			title := strings.TrimSpace(strings.Join(args[1:], " "))
			if title == "" {
				return usageErr(errors.New("conversation title must not be empty"))
			}
			st, err := openStore()
			if err != nil {
				return configErr(err)
			}
			defer st.Close()
			if err := st.SetTitle(args[0], title); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return notFoundErr(err)
				}
				return configErr(err)
			}
			if flags.asJSON {
				return printJSONFilteredTo(cmd.OutOrStdout(), map[string]any{
					"ok": true, "conversation_id": args[0], "title": title,
				}, flags)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "conversation %s renamed\n", args[0])
			return nil
		},
	}
}

func newChatsDeleteCmd(flags *rootFlags) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a conversation, its messages, and run records",
		Example: `  hollis chats delete <id> --yes
  hollis chats delete <id>          # asks for confirmation`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usageErr(errors.New("usage: hollis chats delete <id>"))
			}
			if !yes {
				if flags.noInput || flags.asJSON {
					return usageErr(errors.New("chats delete requires --yes in JSON, --no-input, or agent mode"))
				}
				fmt.Fprint(cmd.ErrOrStderr(), "Delete this conversation? [y/N] ")
				line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				answer := strings.ToLower(strings.TrimSpace(line))
				if answer != "y" && answer != "yes" {
					return nil
				}
			}
			st, err := openStore()
			if err != nil {
				return configErr(err)
			}
			defer st.Close()
			unlock, err := lockChat(cmd.Context(), st)
			if err != nil {
				return err
			}
			err = st.DeleteConversation(args[0])
			unlock()
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return notFoundErr(err)
				}
				return configErr(err)
			}
			if flags.asJSON {
				return printJSONFilteredTo(cmd.OutOrStdout(), map[string]any{
					"ok": true, "conversation_id": args[0], "deleted": true,
				}, flags)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "conversation %s deleted\n", args[0])
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "Skip confirmation (for scripts and agents)")
	return cmd
}

// interactiveStdin reports whether stdin is an interactive terminal.
// Package var so tests can stub terminal-ness.
var interactiveStdin = func() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// terminalOutput reports whether human-facing output is attached to a terminal.
// Structured and redirected output deliberately remains byte-for-byte intact.
var terminalOutput = func(w io.Writer) bool {
	file, ok := w.(*os.File)
	if !ok {
		return false
	}
	_, err := unix.IoctlGetWinsize(int(file.Fd()), unix.TIOCGWINSZ)
	return err == nil
}

func humanTerminalText(w io.Writer, value string) string {
	if !terminalOutput(w) {
		return value
	}
	return sanitizeTerminalText(value)
}

func sanitizeTerminalText(value string) string {
	var sanitized strings.Builder
	for _, character := range value {
		switch {
		case character == '\n' || character == '\t':
			sanitized.WriteRune(character)
		case character < 0x20 || character == 0x7f || character >= 0x80 && character <= 0x9f:
			fmt.Fprintf(&sanitized, "\\u%04x", character)
		default:
			sanitized.WriteRune(character)
		}
	}
	return sanitized.String()
}

func truncateTitle(prompt string) string {
	r := []rune(strings.TrimSpace(strings.SplitN(prompt, "\n", 2)[0]))
	if len(r) > 60 {
		return strings.TrimSpace(string(r[:57])) + "..."
	}
	return string(r)
}
