package cmdagent

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/sneat-dev/wb/internal/agents"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/spf13/cobra"
)

// ImageOperations is the agent container image service the image leaves use.
type ImageOperations interface {
	Build(ctx context.Context, apply bool, progress io.Writer) (agents.ImageBuildResult, error)
	Verify(ctx context.Context, ref string) (agents.ImageVerifyResult, error)
}

// NewImage is `wb agent image`, the parent of build and verify.
func NewImage(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	command := &cobra.Command{
		Use:   "image",
		Short: "Build and verify the keyless container image that contained agent lanes run in",
		Long: `Build and verify the container image behind agents.execution.

Each host builds its own image from the recipe embedded in this binary and
verifies it. Admission runs only an image that has a passing verification
receipt for this binary's recipe, so a hand-built image must pass
` + "`wb agent image verify`" + ` before it can run.`,
	}
	command.AddCommand(newImageBuildCmd(runtime, deps), newImageVerifyCmd(runtime, deps))
	return command
}

func newImageBuildCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var jsonOut, apply bool
	command := &cobra.Command{
		Use:   "build",
		Short: "Build the agent container image for this host and verify it",
		Long: `Build the embedded recipe for this Docker Engine's native platform (linux/arm64
or linux/amd64), verify the result and print its image ID. Nothing is pushed
and no registry is used.

To use the image, set agents.execution.image in ~/.config/wb/wb.yaml to the
printed ID. A build stops before building when the provider credential cannot
be resolved, and a rejected image is removed only if this build created it;
one that already existed, or that wb.yaml names, is kept (build.kept-preexisting,
build.kept-configured). Builds on one engine run one at a time
(build.lock-unavailable when the lock cannot be taken). Once that key exists, a later rebuild can pass --apply, which
rewrites only that key after copying wb.yaml to a timestamped backup beside
it; --apply refuses a wb.yaml without agents.execution.image. Check the image
later with:

  wb agent image verify

An image ID is meaningful only on the host that built it; run this command on
every host.`,
		Example: `wb agent image build
wb agent image build --apply`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := deps.Image.Build(command.Context(), apply, command.ErrOrStderr())
			if err != nil {
				return err
			}
			if jsonOut {
				if err := writeAgentJSON(command.OutOrStdout(), result); err != nil {
					return err
				}
			} else if err := printImageBuild(command.OutOrStdout(), result); err != nil {
				return err
			}
			if len(result.Findings) != 0 || result.ImageID == "" {
				return runtime.ExitError(shared.ExitFindings, "the image was not built and verified")
			}
			return nil
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "after verification, rewrite agents.execution.image in wb.yaml (with a backup)")
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func printImageBuild(writer io.Writer, result agents.ImageBuildResult) error {
	if len(result.Findings) != 0 {
		_, err := fmt.Fprintf(writer, "not built: %s\n", strings.Join(result.Findings, ", "))
		if err == nil && result.RejectedImageRemoved != nil {
			_, err = fmt.Fprintf(writer, "rejected image removed: %t\n", *result.RejectedImageRemoved)
		}
		return err
	}
	_, err := fmt.Fprintf(writer, "image: %s\nplatform: %s\nrecipe: %s\ncontract: %s\n", result.ImageID, result.Platform, result.RecipeDigest, result.Contract)
	if err == nil && result.Applied {
		_, err = fmt.Fprintf(writer, "applied: agents.execution.image updated (backup %s)\n", result.Backup)
	}
	if err == nil && !result.Applied {
		_, err = fmt.Fprintf(writer, "set agents.execution.image to the line above, or rerun with --apply\n")
	}
	return err
}

func newImageVerifyCmd(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var jsonOut bool
	command := &cobra.Command{
		Use:   "verify [<image>]",
		Short: "Verify an agent container image and record its verification receipt",
		Long: `Verify the image that agents.execution.image names, or the one given. The
status is exactly one of current, stale, missing or invalid:

  missing  this host's Docker Engine does not have the image
  stale    a passing receipt exists for another recipe; rebuild with
           wb agent image build
  current  every check passed; the receipt is written or refreshed
  invalid  a check failed; any earlier receipt is revoked

Exit code 0 is current; 1 is stale, missing or invalid. Findings are fixed
rule identifiers: nothing the image controls is ever printed.

To set the image, put the ID printed by wb agent image build under
agents.execution.image in ~/.config/wb/wb.yaml.`,
		Example: `wb agent image verify
wb agent image verify sha256:<64 hex>`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			reference := ""
			if len(args) == 1 {
				reference = args[0]
			}
			result, err := deps.Image.Verify(command.Context(), reference)
			if err != nil {
				// Verify reports only usage errors this way; every operational
				// failure is an invalid status with a fixed finding.
				return runtime.ExitError(shared.ExitUsage, err.Error())
			}
			if jsonOut {
				if err := writeAgentJSON(command.OutOrStdout(), result); err != nil {
					return err
				}
			} else if err := printImageVerify(command.OutOrStdout(), result); err != nil {
				return err
			}
			if result.Status != agents.ImageStatusCurrent {
				return runtime.ExitError(shared.ExitFindings, "image status: "+result.Status)
			}
			return nil
		},
	}
	shared.AddJSONFormatFlags(command, &jsonOut)
	return command
}

func printImageVerify(writer io.Writer, result agents.ImageVerifyResult) error {
	if _, err := fmt.Fprintf(writer, "status: %s\nimage: %s\nrecipe: %s\n", result.Status, result.ImageID, result.RecipeDigest); err != nil {
		return err
	}
	for _, finding := range result.Findings {
		if _, err := fmt.Fprintf(writer, "finding: %s\n", finding); err != nil {
			return err
		}
	}
	return nil
}
