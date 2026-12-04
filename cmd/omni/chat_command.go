package main

import (
	"context"
	"errors"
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
one message per line and prints each answer, exiting non-zero if a question
went unanswered:

  echo "how many users signed up last week?" | omni chat -m <model-id>`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			if !cmd.Flags().Changed("profile") {
				if p := os.Getenv("OMNI_CHAT_PROFILE"); p != "" {
					if err := cmd.Flags().Set("profile", p); err != nil {
						return err
					}
				}
			}
			profile, _ := cmd.Flags().GetString("profile")

			client := chat.NewClient(func() (*config.ResolvedConfig, error) { return resolveConfig(cmd) })
			session := chat.NewSession(profile, chat.NewStore(config.Dir()))
			if model != "" {
				session.SetModel(model, "")
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()

			err := runChat(ctx, cmd, session, client, resume)
			if errors.Is(err, chat.ErrAskFailed) {
				// Each failure was reported as it happened.
				cmd.SilenceErrors = true
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&model, "model", "m", "", "ID of the model to ask (default: the one used last with this profile)")
	cmd.Flags().StringVar(&resume, "resume", "", "resume a conversation: --resume=<conversation-id>, or --resume to pick from recent ones")
	cmd.Flags().Lookup("resume").NoOptDefVal = resumePick
	root.AddCommand(cmd)
}

// runChat runs the chat line by line over the command's streams.
func runChat(ctx context.Context, cmd *cobra.Command, session *chat.Session, client *chat.Client, resume string) error {
	stdoutTTY := false
	if f, ok := cmd.OutOrStdout().(*os.File); ok {
		stdoutTTY = term.IsTerminal(int(f.Fd()))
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
	if resume != "" {
		id := resume
		if id == resumePick {
			id = ""
		}
		lines.Resume(ctx, id)
	}
	return lines.Run(ctx)
}
