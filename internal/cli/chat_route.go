// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kamenxrider/hollis/internal/chat"
	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/store"
	"github.com/spf13/cobra"
)

const autoChatNotice = "Auto tries Cloud first. Hollis saves the first successful text route for future turns."

func localImageGenerationError() error {
	return usageErr(errors.New("local does not support image generation. Choose a future text route with --model on-device or use hollis image generate without a chat. Both use a separate image bridge"))
}

func chatRouteCommand(id string) string {
	return "hollis chats set-route " + id + " --model on-device"
}

func requireChatRoute(conv store.Conversation) error {
	model := runner.Model(conv.Model)
	if model == runner.ModelAuto {
		contract := runner.ErrorContractFor(runner.KindChatRouteRequired)
		return &cliError{
			code: contract.ExitCode, machineCode: contract.MachineCode,
			err:        fmt.Errorf("choose a text route before replaying stored chat history. For On-Device, run %s", chatRouteCommand(conv.ID)),
			suggestion: chatRouteCommand(conv.ID),
		}
	}
	if _, ok := runner.Spec(model); !ok {
		return configErr(errors.New("this chat has an unknown text route. Inspect it locally with hollis chats show " + conv.ID))
	}
	return nil
}

func uncertainChatHistory(id string) error {
	return configErr(fmt.Errorf("cannot verify an older image record. Replay is blocked. Inspect it locally with hollis chats show %s and start a new chat", id))
}

func lockChat(ctx context.Context, st *store.Store) (func() error, error) {
	unlock, err := st.LockContinuation(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, timeoutErr(fmt.Errorf("wait for chat continuation lock: %w", err))
		}
		if errors.Is(err, context.Canceled) {
			return nil, transportErr(fmt.Errorf("wait for chat continuation lock: %w", err))
		}
		return nil, configErr(fmt.Errorf("serialize chat continuation: %w", err))
	}
	if err := ctx.Err(); err != nil {
		unlock()
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, timeoutErr(err)
		}
		return nil, transportErr(err)
	}
	return unlock, nil
}

// readChatHistory runs under the same lock as append, deletion and route
// selection. A REPL may have been idle since it observed the original row.
func readChatHistory(st *store.Store, expected store.Conversation) ([]store.Message, error) {
	current, err := st.GetConversation(expected.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFoundErr(err)
	}
	if err != nil {
		return nil, configErr(err)
	}
	if err := requireChatRoute(current); err != nil {
		return nil, err
	}
	if current.Model != expected.Model || current.CreatedAt != expected.CreatedAt {
		return nil, usageErr(errors.New("the chat changed while waiting. Review it with hollis chats show " + current.ID + " before continuing"))
	}
	history, err := st.Messages(current.ID)
	if err != nil {
		return nil, configErr(err)
	}
	return history, nil
}

// Input may have blocked since the chat was opened. Recheck before accessing
// an attachment or starting a tool server, release the lock before any user
// interaction and check again at the actual model dispatch.
func preflightChatAttachment(ctx context.Context, st *store.Store, conv store.Conversation, timeout time.Duration) error {
	if conv.ID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	unlock, err := lockChat(ctx, st)
	if err != nil {
		return err
	}
	defer unlock()
	history, err := readChatHistory(st, conv)
	if err != nil {
		return err
	}
	if _, err := store.ReplayMessages(history); err != nil {
		return uncertainChatHistory(conv.ID)
	}
	return nil
}

// Validate unprojected artifacts before replacing them. Ordinary text chats
// retain their explicit context-shortening options.
func textReplay(history []store.Message, conv store.Conversation, prompt string) ([]store.Message, error) {
	for _, message := range history {
		if !message.ImageArtifact {
			continue
		}
		rendered := chat.ShortcutTranscript(history, prompt, "")
		if conv.Model == string(runner.ModelLocal) {
			rendered = chat.RenderTranscript(history, prompt)
		}
		if err := chat.ValidateTranscript(history, rendered); err != nil {
			return nil, usageErr(err)
		}
		break
	}
	projected, err := store.ReplayMessages(history)
	if err != nil {
		return nil, uncertainChatHistory(conv.ID)
	}
	return projected, nil
}

func newChatsSetRouteCmd(flags *rootFlags) *cobra.Command {
	var model string
	var allowRemote bool
	cmd := &cobra.Command{
		Use:   "set-route <id> --model <tier>",
		Short: "Choose the future text route once for an unresolved auto chat",
		Long: `Choose a concrete text route for a chat still stored as auto.
This local change runs no model. Future turns replay stored history to the
chosen route. Inspect it first with hollis chats show <id>. Cloud, Cloud Pro
and ChatGPT require --allow-remote-replay. The choice cannot be changed here.
Image generation remains a separate request to the selected image bridge.`,
		Example: `  hollis chats set-route <id> --model on-device
  hollis chats set-route <id> --model cloud --allow-remote-replay`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m := runner.Model(model)
			if _, ok := runner.Spec(m); !ok {
				return usageErr(errors.New("set-route requires --model on-device, local, cloud, cloud-pro or chatgpt"))
			}
			remote := m != runner.ModelOnDevice && m != runner.ModelLocal
			if remote && !allowRemote {
				return usageErr(errors.New("future turns will replay stored history to a remote route. Review with hollis chats show <id> and pass --allow-remote-replay to approve"))
			}
			if !remote && allowRemote {
				return usageErr(errors.New("--allow-remote-replay applies only to cloud, cloud-pro and chatgpt"))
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
			err = st.SetConversationRoute(args[0], model)
			unlock()
			switch {
			case errors.Is(err, store.ErrNotFound):
				return notFoundErr(err)
			case errors.Is(err, store.ErrRouteAlreadySet):
				return usageErr(errors.New("this chat already has a concrete route. Only unresolved auto chats can be changed"))
			case errors.Is(err, store.ErrIncompatibleRoute):
				return usageErr(errors.New("this route is incompatible with the stored history. Generated image chats cannot select local and tool histories require local"))
			case errors.Is(err, store.ErrUncertainArtifact):
				return uncertainChatHistory(args[0])
			case err != nil:
				return configErr(err)
			}
			if flags.asJSON {
				return printJSONFilteredTo(cmd.OutOrStdout(), map[string]any{
					"ok": true, "conversation_id": args[0], "model": model,
				}, flags)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Future text turns will replay stored chat history to %s. No model was called.\n", model)
			return nil
		},
	}
	cmd.Flags().StringVarP(&model, "model", "m", "", "Concrete text route for subsequent turns (required)")
	cmd.Flags().BoolVar(&allowRemote, "allow-remote-replay", false, "Approve future replay of stored history to the selected remote route")
	return cmd
}
