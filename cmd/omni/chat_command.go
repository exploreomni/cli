package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/exploreomni/omni-cli/internal/chat"
	"github.com/exploreomni/omni-cli/internal/config"
)

// resumePick is --resume's value when it is given without one: pick the
// conversation from a list.
const resumePick = "pick"

// addChatCommand registers `omni chat`, an interactive conversation with Omni
// AI over the AI job endpoints.
func addChatCommand(root *cobra.Command) {
	var model, resume string
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "Chat with Omni AI in the terminal",
		Long: `Chat with Omni AI in the terminal.

Each message is sent to a model as an AI job; the answer, the rows of the
query it ran and a link to the conversation in Omni are shown when the job
finishes. Follow-up messages continue the same conversation. Type /help
inside the chat for its commands.

The model, topic and branch are remembered per profile. The profile is
--profile, else OMNI_CHAT_PROFILE, else the default profile.

At a terminal the chat is full-screen. When input or output is piped it reads
one message per line and prints each answer to stdout, with progress and
notes on stderr, exiting non-zero if a question went unanswered. Nothing is
asked for in this mode, so the model comes from -m or the one remembered:

  echo "how many users signed up last week?" | omni chat -m <model-id>`,
		// --resume takes its ID optionally, so one written after a space
		// arrives as an argument.
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && resume == resumePick {
				return nil
			}
			return cobra.NoArgs(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			if len(args) == 1 {
				resume = args[0]
			}
			if !cmd.Flags().Changed("profile") {
				if p := os.Getenv("OMNI_CHAT_PROFILE"); p != "" {
					if err := cmd.Flags().Set("profile", p); err != nil {
						return err
					}
				}
			}
			profile, _ := cmd.Flags().GetString("profile")
			if profile == "" {
				// Name the default profile, so the chat shows and remembers
				// its scope under the profile actually in use.
				if cfg, err := config.Load(); err == nil {
					profile = cfg.DefaultProfile
				}
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()

			client := chat.NewClient(func() (*config.ResolvedConfig, error) { return resolveConfig(cmd) })
			session := chat.NewSession(profile, chat.NewStore(config.Dir()))
			if model != "" {
				m, err := chat.ResolveModel(ctx, client, model)
				if err != nil {
					return fmt.Errorf("--model: %w (profile %s; --profile selects another)", err, session.Profile)
				}
				session.SetModel(m.ID, m.Name)
			}

			err := runChat(ctx, cmd, session, client, resume)
			if errors.Is(err, chat.ErrAskFailed) {
				// Each failure was reported as it happened.
				cmd.SilenceErrors = true
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&model, "model", "m", "", "ID or name of the model to ask (default: the one used last with this profile)")
	cmd.Flags().StringVar(&resume, "resume", "", "resume a conversation: --resume <conversation-id>, or --resume alone to pick from recent ones")
	cmd.Flags().Lookup("resume").NoOptDefVal = resumePick
	root.AddCommand(cmd)
}

// runChat runs the chat full-screen when the command's input and output are
// both a terminal, and line by line otherwise.
func runChat(ctx context.Context, cmd *cobra.Command, session *chat.Session, client *chat.Client, resume string) error {
	resumeID, pick := resume, resume == resumePick
	if pick {
		resumeID = ""
	}
	stdinTTY, stdoutTTY := streamIsTerminal(cmd.InOrStdin()), streamIsTerminal(cmd.OutOrStdout())
	if stdinTTY && stdoutTTY {
		return chat.RunTUI(ctx, session, client, resumeID, pick)
	}
	if pick {
		return errors.New("--resume needs a conversation ID when input or output is not a terminal: --resume <conversation-id>")
	}
	lines := &chat.Lines{
		Session: session,
		Client:  client,
		In:      cmd.InOrStdin(),
		Out:     cmd.OutOrStdout(),
		Err:     cmd.ErrOrStderr(),
		Styled:  stdoutTTY,
		Width:   terminalWidth(),
	}
	if resumeID != "" && !lines.Resume(ctx, resumeID) {
		return chat.ErrAskFailed
	}
	return lines.Run(ctx)
}

// streamIsTerminal reports whether a command stream is a terminal.
func streamIsTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
