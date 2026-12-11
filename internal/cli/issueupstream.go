package cli

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/lezli01/vincent/internal/apiclient"
)

// The upstream commands (task 172 decisions 8, 10, 11): an imported issue is
// vincent's own, the poll only notes what moved on its tracker, and these
// take upstream's content in again or set the note aside. Neither writes to
// the tracker.

func newIssueRefreshCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "refresh <id>",
		Short: "Re-pull an imported issue's content from its tracker",
		Long: "Reads the issue from its tracker now and replaces its title, description and\n" +
			"labels with the tracker's, appends the comments added there since, and clears\n" +
			"its upstream note. Local comments and the issue's state are never touched,\n" +
			"and nothing is written to the tracker.\n\n" +
			"It overwrites local edits, so it asks first on a terminal; anywhere else pass\n" +
			"--yes. A local issue, or one a rebind left unbound, has nothing to re-pull.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIssueID(args[0])
			if err != nil {
				return err
			}
			if !yes && !confirmRepull(cmd, id) {
				return exitError{code: 1}
			}
			return withClient(cmd, func(ctx context.Context, c *apiclient.Client) error {
				iss, err := c.RefreshIssue(ctx, id)
				if err != nil {
					return issueFail(cmd, err)
				}
				return printIssueLine(cmd, "re-pulled", &iss)
			})
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "re-pull without asking, overwriting local edits to the title, description and labels")
	jsonFlag(cmd)
	return cmd
}

func newIssueDismissCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "dismiss <id>",
		Short: "Dismiss an imported issue's upstream note",
		Long: "Clears the note the poll raised when the issue was closed, reopened or edited\n" +
			"on its tracker. Nothing else changes; the next change upstream raises it again.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIssueID(args[0])
			if err != nil {
				return err
			}
			return withClient(cmd, func(ctx context.Context, c *apiclient.Client) error {
				iss, err := c.DismissIssueUpstreamNote(ctx, id)
				if err != nil {
					return issueFail(cmd, err)
				}
				return printIssueLine(cmd, "dismissed the upstream note on", &iss)
			})
		},
	}
	jsonFlag(cmd)
	return cmd
}

// confirmRepull asks on a terminal before a re-pull overwrites local edits,
// and refuses anywhere else: a script or an agent passes --yes.
func confirmRepull(cmd *cobra.Command, id int64) bool {
	in, ok := cmd.InOrStdin().(*os.File)
	if !ok || !isTTY(in) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
			"Error: re-pulling issue %d overwrites its title, description and labels; pass --yes to confirm\n", id)
		return false
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
		"Issue %d's title, description and labels will be replaced with its tracker's. Re-pull? [y/N] ", id)
	return readYes(in)
}
