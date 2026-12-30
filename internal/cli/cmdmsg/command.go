package cmdmsg

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/spf13/cobra"
)

type Request struct {
	Verb, Worktree, Recipient, Key, Text, ID, Cursor, Page, Until, Entry string
	Broadcast, Unread, UnreadSet                                         bool
	Timeout                                                              time.Duration
	Decision                                                             *Question
}

type Question struct {
	Assignee, Recommended, Repo, Task, Effort string
	Choices                                   []string
	Blocking                                  bool
}

type Result struct {
	Text string
	JSON any
}

type Execute func(context.Context, Request) (Result, error)

// New constructs the local messaging command family. The executor selects the
// authority from the invocation root rather than from the individual message.
func New(execute Execute) *cobra.Command {
	return NewWithShared(execute, nil)
}

// NewWithShared admits a named pilot backend explicitly. Resolver errors
// cannot fall through to ordinary local mail.
func NewWithShared(execute Execute, shared func(string) (Execute, error)) *cobra.Command {
	var board, format string
	root := &cobra.Command{Use: "msg", Short: "Exchange messages with joined worktree sessions",
		Long: "Exchange messages with joined worktree sessions. The default local MessageBoard has no age limit. " +
			"Local cleanup requires every recipient to read and acknowledge the message and at least 90 days since the final acknowledgment. " +
			"Isolated pilots have a separate 30-day posting window."}
	root.PersistentFlags().StringVar(&board, "board", "local", "message board (local by default)")
	root.PersistentFlags().StringVar(&format, "format", "text", "result format (text or json)")

	add := func(use, short string, args cobra.PositionalArgs, prepare func(*cobra.Command, []string, *Request) error) *cobra.Command {
		command := &cobra.Command{Use: use, Short: short,
			Args: func(cmd *cobra.Command, argsList []string) error {
				if format != "text" && format != "json" {
					return fmt.Errorf("--format must be text or json")
				}
				return args(cmd, argsList)
			},
			RunE: func(cmd *cobra.Command, args []string) error {
				run := execute
				if board != "local" {
					if shared == nil {
						return fmt.Errorf("shared boards are unavailable in this build")
					}
					var err error
					run, err = shared(board)
					if err != nil {
						return err
					}
				}
				request := Request{Verb: cmd.Name()}
				if err := prepare(cmd, args, &request); err != nil {
					return err
				}
				result, err := run(cmd.Context(), request)
				if format == "json" && result.JSON != nil {
					if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(result.JSON); writeErr != nil {
						return writeErr
					}
				} else if format == "text" && result.Text != "" {
					if _, writeErr := fmt.Fprint(cmd.OutOrStdout(), result.Text); writeErr != nil {
						return writeErr
					}
				}
				return err
			},
		}
		root.AddCommand(command)
		return command
	}

	var recipient, target, about, sendKey, sendFile string
	send := add("send [text]", "Send to an exact session or broadcast to a joined worktree", cobra.MaximumNArgs(1),
		func(cmd *cobra.Command, args []string, request *Request) error {
			switch {
			case recipient != "" && target == "":
				request.Worktree, request.Recipient = about, recipient
			case target != "" && recipient == "" && about == "":
				request.Worktree, request.Broadcast = target, true
			default:
				return fmt.Errorf("choose --to-session with optional --about-worktree, or --to-worktree")
			}
			request.Key = sendKey
			var err error
			request.Text, err = messageText(cmd, args, sendFile)
			return err
		})
	send.Flags().StringVar(&recipient, "to-session", "", "exact joined recipient WB session ID")
	send.Flags().StringVar(&target, "to-worktree", "", "broadcast to joined peers on this checkout")
	send.Flags().StringVar(&about, "about-worktree", "", "exact checkout shared with the recipient")
	addMessageFlags(send, &sendKey, &sendFile)

	for _, leaf := range []struct {
		name, short       string
		hasID, withUnread bool
	}{
		{"inbox", "List pending messages and owner notices", false, true},
		{"ack", "Acknowledge one addressed message", true, false},
		{"read", "Mark one addressed message read", true, false},
		{"thread", "Show a private conversation", true, false},
		{"history", "List authorized message history", false, false},
	} {
		var checkout, page, entry string
		var unread bool
		use, args := leaf.name, cobra.NoArgs
		if leaf.hasID {
			use, args = use+" <message-id>", cobra.ExactArgs(1)
		}
		command := add(use, leaf.short, args, func(cmd *cobra.Command, args []string, request *Request) error {
			request.Worktree, request.Unread, request.Page, request.Entry = checkout, unread, page, entry
			request.UnreadSet = cmd.Flags().Changed("unread")
			if len(args) != 0 {
				request.ID = args[0]
			}
			return nil
		})
		addWorktreeFlag(command, &checkout)
		if leaf.name == "inbox" || leaf.name == "history" || leaf.name == "thread" {
			addPageFlag(command, &page)
		}
		if shared != nil && (leaf.name == "read" || leaf.name == "ack") {
			command.Flags().StringVar(&entry, "entry", "", "exact delivered entry on an isolated shared board")
		}
		if leaf.withUnread {
			command.Flags().BoolVar(&unread, "unread", false, "show only unread messages")
		}
	}

	var searchWorktree, searchPage string
	search := add("search <text>", "Search retained message history", cobra.ExactArgs(1),
		func(_ *cobra.Command, args []string, request *Request) error {
			request.Worktree, request.Text, request.Page = searchWorktree, args[0], searchPage
			return nil
		})
	addWorktreeFlag(search, &searchWorktree)
	addPageFlag(search, &searchPage)

	var replyKey, replyFile, replyWorktree string
	reply := add("reply <message-id> [text]", "Reply to a private conversation", cobra.RangeArgs(1, 2),
		func(cmd *cobra.Command, args []string, request *Request) error {
			request.Worktree, request.ID, request.Key = replyWorktree, args[0], replyKey
			var err error
			request.Text, err = messageText(cmd, args[1:], replyFile)
			return err
		})
	addWorktreeFlag(reply, &replyWorktree)
	addMessageFlags(reply, &replyKey, &replyFile)

	var waitWorktree, cursor, waitID, until string
	var timeout time.Duration
	var waitUnread bool
	wait := add("wait", "Wait for new eligible activity", cobra.NoArgs,
		func(cmd *cobra.Command, _ []string, request *Request) error {
			waitFor := timeout
			if board != "local" && !cmd.Flags().Changed("timeout") {
				waitFor = sharedMaxWait
			}
			if waitFor <= 0 {
				return fmt.Errorf("--timeout must be positive")
			}
			request.Worktree, request.Cursor, request.Unread, request.Timeout = waitWorktree, cursor, waitUnread, waitFor
			request.UnreadSet = cmd.Flags().Changed("unread")
			request.ID, request.Until = waitID, until
			return nil
		})
	addWorktreeFlag(wait, &waitWorktree)
	wait.Flags().StringVar(&cursor, "cursor", "", "activity cursor returned by inbox or wait")
	wait.Flags().BoolVar(&waitUnread, "unread", false, "watch only unread activity")
	wait.Flags().DurationVar(&timeout, "timeout", 0, "maximum time to wait")
	wait.Flags().StringVar(&waitID, "id", "", "question ID to watch on an isolated shared board")
	wait.Flags().StringVar(&until, "until", "", "shared decision outcome to await (answered)")

	var removeCheckout, removeSession string
	remove := add("remove", "Remove an independently verified dead peer from the local pilot", cobra.NoArgs,
		func(_ *cobra.Command, _ []string, request *Request) error {
			if removeCheckout == "" || removeSession == "" {
				return fmt.Errorf("--worktree and --session are required")
			}
			request.Worktree, request.Recipient = removeCheckout, removeSession
			return nil
		})
	addWorktreeFlag(remove, &removeCheckout)
	remove.Flags().StringVar(&removeSession, "session", "", "exact dead joined session ID")

	if shared != nil {
		var question Question
		var aboutCheckout, askKey, askFile string
		ask := add("ask [text]", "Ask a private question on an isolated shared board", cobra.MaximumNArgs(1),
			func(cmd *cobra.Command, args []string, request *Request) error {
				request.Decision = &question
				request.Worktree, request.Key = aboutCheckout, askKey
				var err error
				request.Text, err = messageText(cmd, args, askFile)
				return err
			})
		ask.Flags().StringVar(&question.Assignee, "to", "", "exact assignee on the shared board")
		ask.Flags().StringVar(&aboutCheckout, "about-worktree", "", "authorized worktree context")
		ask.Flags().StringVar(&question.Repo, "about-repo", "", "authorized repository context")
		ask.Flags().StringVar(&question.Task, "about-task", "", "authorized task context")
		ask.Flags().StringVar(&question.Effort, "about-effort", "", "authorized effort context")
		ask.Flags().StringArrayVar(&question.Choices, "option", nil, "one allowed choice (repeatable)")
		ask.Flags().StringVar(&question.Recommended, "recommend", "", "recommended option")
		ask.Flags().BoolVar(&question.Blocking, "blocking", false, "show this question as blocking")
		addMessageFlags(ask, &askKey, &askFile)

		var pendingPage string
		pending := add("pending", "List questions assigned to the requesting session", cobra.NoArgs,
			func(_ *cobra.Command, _ []string, request *Request) error {
				request.Page = pendingPage
				return nil
			})
		addPageFlag(pending, &pendingPage)
		var answerKey, answerFile string
		answer := add("answer <id> [text]", "Submit an answer as the assigned shared agent", cobra.RangeArgs(1, 2),
			func(cmd *cobra.Command, args []string, request *Request) error {
				request.ID, request.Key = args[0], answerKey
				var err error
				request.Text, err = messageText(cmd, args[1:], answerFile)
				return err
			})
		addMessageFlags(answer, &answerKey, &answerFile)
		var cancelKey string
		cancel := add("cancel <id>", "Cancel a pending question as its requester", cobra.ExactArgs(1),
			func(_ *cobra.Command, args []string, request *Request) error {
				request.ID, request.Key = args[0], cancelKey
				return nil
			})
		cancel.Flags().StringVar(&cancelKey, "idempotency-key", "", "stable client retry key")
	}

	return root
}

func addWorktreeFlag(command *cobra.Command, checkout *string) {
	command.Flags().StringVar(checkout, "worktree", "", "exact checkout path or ID")
}

func addPageFlag(command *cobra.Command, page *string) {
	command.Flags().StringVar(page, "page", "", "continue the same listing from its next page")
}

func addMessageFlags(command *cobra.Command, key, file *string) {
	command.Flags().StringVar(key, "idempotency-key", "", "stable client retry key")
	command.Flags().StringVar(file, "message-file", "", "message body file, or - for stdin")
}

func messageText(cmd *cobra.Command, args []string, file string) (string, error) {
	if (len(args) == 1) == (file != "") {
		return "", fmt.Errorf("provide one text argument or --message-file")
	}
	var text string
	switch file {
	case "":
		text = args[0]
	case "-":
		body, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), worktreecollab.MaxMessageBodyBytes+1))
		if err != nil {
			return "", err
		}
		text = string(body)
	default:
		input, err := os.Open(filepath.Clean(file))
		if err != nil {
			return "", err
		}
		defer func() { _ = input.Close() }()
		body, err := io.ReadAll(io.LimitReader(input, worktreecollab.MaxMessageBodyBytes+1))
		if err != nil {
			return "", err
		}
		text = string(body)
	}
	if len(text) > worktreecollab.MaxMessageBodyBytes {
		return "", fmt.Errorf("message exceeds %d bytes", worktreecollab.MaxMessageBodyBytes)
	}
	// Exact retries of preexisting local file requests may be empty.
	// The store checks the earlier request before rejecting any fresh send.
	legacyFileRetry := cmd.Name() == "send" && file != ""
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" && !legacyFileRetry {
		return "", fmt.Errorf("message must contain non-empty UTF-8 text")
	}
	return text, nil
}
