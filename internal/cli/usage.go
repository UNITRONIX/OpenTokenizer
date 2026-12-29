package cli

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

func newUsageCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Inspect recorded token usage",
	}
	var sinceRaw string
	summary := &cobra.Command{
		Use:   "summary",
		Short: "Show token usage grouped by model",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var since time.Time
			if sinceRaw != "" {
				d, err := time.ParseDuration(sinceRaw)
				if err != nil {
					return fmt.Errorf("invalid --since %q (expected a duration such as 24h or 1h30m)", sinceRaw)
				}
				since = time.Now().UTC().Add(-d)
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rows, err := a.Store.UsageSummary(ctx, since)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				fmt.Println("No usage recorded yet.")
				return nil
			}

			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "MODEL\tPROVIDER\tREQUESTS\tERRORS\tPROMPT TOKENS\tCOMPLETION TOKENS\tTHINKING TOKENS\tTOOL CALLS")
			var (
				reqs, errs, prompt, completion, thinking, toolCalls int64
			)
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\n",
					r.ModelID, r.Provider, r.Requests, r.Errors,
					r.PromptTokens, r.CompletionTokens, r.ThinkingTokens, r.ToolCalls)
				reqs += r.Requests
				errs += r.Errors
				prompt += r.PromptTokens
				completion += r.CompletionTokens
				thinking += r.ThinkingTokens
				toolCalls += r.ToolCalls
			}
			fmt.Fprintf(tw, "TOTAL\t\t%d\t%d\t%d\t%d\t%d\t%d\n", reqs, errs, prompt, completion, thinking, toolCalls)
			return tw.Flush()
		},
	}
	summary.Flags().StringVar(&sinceRaw, "since", "", "only include events newer than this duration, e.g. 24h")
	cmd.AddCommand(summary)
	return cmd
}
