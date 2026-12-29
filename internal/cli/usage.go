package cli

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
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

	var (
		by, format, reportSince, reportUntil string
		accountIDInt                         int64
	)
	report := &cobra.Command{
		Use:   "report",
		Short: "Show a richer usage report by model or day (table or CSV)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if by != "model" && by != "day" {
				return fmt.Errorf("--by must be model or day, got %q", by)
			}
			if format != "table" && format != "csv" {
				return fmt.Errorf("--format must be table or csv, got %q", format)
			}
			now := time.Now().UTC()
			filter := store.UsageFilter{AccountID: accountIDInt, ByDay: by == "day"}
			var err error
			if filter.Since, err = parseCLITime(reportSince, now, true); err != nil {
				return fmt.Errorf("--since: %w", err)
			}
			if filter.Until, err = parseCLITime(reportUntil, now, false); err != nil {
				return fmt.Errorf("--until: %w", err)
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			rows, err := a.Store.UsageReport(ctx, filter)
			if err != nil {
				return err
			}
			if format == "csv" {
				cw := csv.NewWriter(os.Stdout)
				header := []string{"account_id", "model_id", "provider", "requests", "errors",
					"prompt_tokens", "completion_tokens", "thinking_tokens", "tool_calls", "cost", "cost_micros"}
				if filter.ByDay {
					header = append([]string{"day"}, header...)
				}
				_ = cw.Write(header)
				for _, r := range rows {
					rec := []string{
						strconv.FormatInt(r.AccountID, 10), r.ModelID, r.Provider,
						strconv.FormatInt(r.Requests, 10), strconv.FormatInt(r.Errors, 10),
						strconv.FormatInt(r.PromptTokens, 10), strconv.FormatInt(r.CompletionTokens, 10),
						strconv.FormatInt(r.ThinkingTokens, 10), strconv.FormatInt(r.ToolCalls, 10),
						config.Price(r.CostMicros).String(), strconv.FormatInt(r.CostMicros, 10),
					}
					if filter.ByDay {
						rec = append([]string{r.Day}, rec...)
					}
					_ = cw.Write(rec)
				}
				cw.Flush()
				return cw.Error()
			}
			if len(rows) == 0 {
				fmt.Println("No usage recorded for this period.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			if filter.ByDay {
				fmt.Fprintln(tw, "DAY\tACCOUNT\tMODEL\tPROVIDER\tREQUESTS\tERRORS\tPROMPT\tCOMPLETION\tTHINKING\tTOOLS\tCOST")
			} else {
				fmt.Fprintln(tw, "ACCOUNT\tMODEL\tPROVIDER\tREQUESTS\tERRORS\tPROMPT\tCOMPLETION\tTHINKING\tTOOLS\tCOST")
			}
			var tr, te, tp, tc, tt, ttools, tcost int64
			for _, r := range rows {
				if filter.ByDay {
					fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n",
						r.Day, r.AccountID, r.ModelID, r.Provider, r.Requests, r.Errors,
						r.PromptTokens, r.CompletionTokens, r.ThinkingTokens, r.ToolCalls,
						config.Price(r.CostMicros).String())
				} else {
					fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n",
						r.AccountID, r.ModelID, r.Provider, r.Requests, r.Errors,
						r.PromptTokens, r.CompletionTokens, r.ThinkingTokens, r.ToolCalls,
						config.Price(r.CostMicros).String())
				}
				tr += r.Requests
				te += r.Errors
				tp += r.PromptTokens
				tc += r.CompletionTokens
				tt += r.ThinkingTokens
				ttools += r.ToolCalls
				tcost += r.CostMicros
			}
			if filter.ByDay {
				fmt.Fprintf(tw, "TOTAL\t\t\t\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n",
					tr, te, tp, tc, tt, ttools, config.Price(tcost).String())
			} else {
				fmt.Fprintf(tw, "TOTAL\t\t\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n",
					tr, te, tp, tc, tt, ttools, config.Price(tcost).String())
			}
			return tw.Flush()
		},
	}
	report.Flags().Int64Var(&accountIDInt, "account", 0, "only include events of this account id")
	report.Flags().StringVar(&reportSince, "since", "", "period start: duration (24h), YYYY-MM-DD or RFC3339")
	report.Flags().StringVar(&reportUntil, "until", "", "period end, exclusive: YYYY-MM-DD or RFC3339")
	report.Flags().StringVar(&by, "by", "model", "grouping: model or day")
	report.Flags().StringVar(&format, "format", "table", "output format: table or csv")
	cmd.AddCommand(summary, report)
	return cmd
}
