package cli

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/app"
	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func parseCLITime(raw string, now time.Time, allowDuration bool) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), nil
	}
	if allowDuration {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			return now.Add(-d), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid time %q: use RFC3339, YYYY-MM-DD or (for --since) a duration such as 24h", raw)
}

func newBillingCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "billing",
		Short: "Billing maintenance and reports",
	}
	var asJSON bool
	maintenance := &cobra.Command{
		Use:   "maintenance",
		Short: "Run billing maintenance once (renewals, credit lot expiry, alerts)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			rep, err := engine.RunMaintenance(ctx, time.Now().UTC())
			if err != nil {
				return err
			}
			if asJSON {
				raw, err := json.MarshalIndent(rep, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
			fmt.Printf("subscriptions refreshed: %d\nsubscriptions expired: %d\ncredit lots expired: %d (%s %s)\nalerts created: %d\nalerts cleared: %d\n",
				rep.SubscriptionsRefreshed, rep.SubscriptionsExpired, rep.LotsExpired,
				config.Price(rep.ExpiredMicros).String(), unitPlural(a.Cfg),
				rep.AlertsCreated, rep.AlertsCleared)
			return nil
		},
	}
	maintenance.Flags().BoolVar(&asJSON, "json", false, "print the report as JSON")
	cmd.AddCommand(maintenance)
	return cmd
}

// --- invoices ---

func newInvoicesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "invoices",
		Short: "Generate and export account invoices",
	}
	cmd.AddCommand(newInvoicesCreateCmd(), newInvoicesListCmd(), newInvoicesShowCmd())
	return cmd
}

func newInvoicesCreateCmd() *cobra.Command {
	var period, from, to string
	cmd := &cobra.Command{
		Use:   "create <account-id>",
		Short: "Generate an invoice for an account and period",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
			if err != nil {
				return err
			}
			if period == "" && (from == "" || to == "") {
				return errors.New("set --period YYYY-MM or both --from and --to (YYYY-MM-DD or RFC3339)")
			}
			now := time.Now().UTC()
			var start, end time.Time
			if period != "" {
				t, err := time.Parse("2006-01", period)
				if err != nil {
					return errors.New("--period must use the YYYY-MM format")
				}
				start = t.UTC()
				end = start.AddDate(0, 1, 0)
			} else {
				if start, err = parseCLITime(from, now, false); err != nil {
					return fmt.Errorf("--from: %w", err)
				}
				if end, err = parseCLITime(to, now, false); err != nil {
					return fmt.Errorf("--to: %w", err)
				}
			}
			if !end.After(start) {
				return errors.New("the period end must be after the start")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			inv, err := engine.BuildInvoice(ctx, id, start, end)
			if err != nil {
				return err
			}
			fmt.Printf("Invoice %s created: id=%d account=%d period=%s..%s total=%s %s\n",
				inv.Number, inv.ID, inv.AccountID,
				inv.PeriodStart.Format("2006-01-02"), inv.PeriodEnd.Format("2006-01-02"),
				config.Price(inv.TotalMicros).String(), unitPlural(a.Cfg))
			return nil
		},
	}
	cmd.Flags().StringVar(&period, "period", "", "calendar month in YYYY-MM format")
	cmd.Flags().StringVar(&from, "from", "", "period start (YYYY-MM-DD or RFC3339)")
	cmd.Flags().StringVar(&to, "to", "", "period end, exclusive (YYYY-MM-DD or RFC3339)")
	return cmd
}

func printInvoicesTable(a *app.App, invoices []store.Invoice, jsonOut bool) error {
	if jsonOut {
		raw, err := json.MarshalIndent(invoices, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tACCOUNT\tNUMBER\tPERIOD\tSTATUS\tTOTAL")
	for _, inv := range invoices {
		fmt.Fprintf(tw, "%d\t%d\t%s\t%s..%s\t%s\t%s %s\n",
			inv.ID, inv.AccountID, inv.Number,
			inv.PeriodStart.Format("2006-01-02"), inv.PeriodEnd.Format("2006-01-02"),
			inv.Status, config.Price(inv.TotalMicros).String(), unitPlural(a.Cfg))
	}
	return tw.Flush()
}

func printInvoiceLinesTable(inv *store.Invoice, unit string, jsonOut bool) error {
	if jsonOut {
		raw, err := json.MarshalIndent(inv, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	}
	fmt.Printf("Invoice %s (account %d, %s .. %s, status %s, total %s %s)\n",
		inv.Number, inv.AccountID, inv.PeriodStart.Format("2006-01-02"),
		inv.PeriodEnd.Format("2006-01-02"), inv.Status,
		config.Price(inv.TotalMicros).String(), unit)
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "DESCRIPTION\tMODEL\tQUANTITY\tUNIT\tAMOUNT")
	for _, l := range inv.Lines {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\n", l.Description, l.ModelID, l.Quantity, l.Unit,
			config.Price(l.AmountMicros).String())
	}
	return tw.Flush()
}

func writeInvoiceCSVFile(inv *store.Invoice) error {
	cw := csv.NewWriter(os.Stdout)
	_ = cw.Write([]string{"description", "model_id", "quantity", "unit", "amount", "amount_micros"})
	for _, l := range inv.Lines {
		_ = cw.Write([]string{l.Description, l.ModelID, strconv.FormatInt(l.Quantity, 10), l.Unit,
			config.Price(l.AmountMicros).String(), strconv.FormatInt(l.AmountMicros, 10)})
	}
	cw.Flush()
	return cw.Error()
}

func newInvoicesListCmd() *cobra.Command {
	var accountID int64
	var format string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List invoices",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			invoices, err := a.Store.ListInvoices(ctx, accountID)
			if err != nil {
				return err
			}
			if format == "csv" {
				cw := csv.NewWriter(os.Stdout)
				_ = cw.Write([]string{"id", "account_id", "number", "period_start", "period_end", "status", "total", "total_micros", "created_at"})
				for _, inv := range invoices {
					_ = cw.Write([]string{
						strconv.FormatInt(inv.ID, 10), strconv.FormatInt(inv.AccountID, 10), inv.Number,
						inv.PeriodStart.Format(time.RFC3339), inv.PeriodEnd.Format(time.RFC3339), inv.Status,
						config.Price(inv.TotalMicros).String(), strconv.FormatInt(inv.TotalMicros, 10),
						inv.CreatedAt.Format(time.RFC3339),
					})
				}
				cw.Flush()
				return cw.Error()
			}
			return printInvoicesTable(a, invoices, asJSON)
		},
	}
	cmd.Flags().Int64Var(&accountID, "account", 0, "only invoices of this account id")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table or csv")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON instead of a table")
	return cmd
}

func newInvoicesShowCmd() *cobra.Command {
	var format string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show an invoice with its lines",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "invoice")
			if err != nil {
				return err
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			inv, err := a.Store.GetInvoice(ctx, id)
			if err != nil {
				return err
			}
			if format == "csv" {
				return writeInvoiceCSVFile(inv)
			}
			return printInvoiceLinesTable(inv, unitPlural(a.Cfg), asJSON)
		},
	}
	cmd.Flags().StringVar(&format, "format", "table", "output format: table or csv")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON instead of a table")
	return cmd
}

// --- orders ---

func newOrdersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "orders",
		Short: "Manage payment orders (top-ups and plan checkouts)",
	}
	cmd.AddCommand(
		newOrdersCreateCmd(),
		newOrdersListCmd(),
		newOrdersShowCmd(),
		newOrdersUpdateCmd(),
	)
	return cmd
}

type cliOrderResponse struct {
	ID          int64  `json:"id"`
	AccountID   int64  `json:"account_id"`
	Kind        string `json:"kind"`
	PlanID      int64  `json:"plan_id,omitempty"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency,omitempty"`
	Status      string `json:"status"`
	Provider    string `json:"provider,omitempty"`
	ProviderRef string `json:"provider_ref,omitempty"`
	Metadata    string `json:"metadata,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	CompletedAt string `json:"completed_at,omitempty"`
}

func orderToCLI(o *store.Order) cliOrderResponse {
	resp := cliOrderResponse{
		ID:          o.ID,
		AccountID:   o.AccountID,
		Kind:        o.Kind,
		PlanID:      o.PlanID,
		AmountCents: o.AmountCents,
		Currency:    o.Currency,
		Status:      o.Status,
		Provider:    o.Provider,
		ProviderRef: o.ProviderRef,
		Metadata:    o.Metadata,
		CreatedAt:   o.CreatedAt.Format(time.RFC3339),
		UpdatedAt:   o.UpdatedAt.Format(time.RFC3339),
	}
	if o.CompletedAt != nil {
		resp.CompletedAt = o.CompletedAt.Format(time.RFC3339)
	}
	return resp
}

func newOrdersCreateCmd() *cobra.Command {
	var (
		accountID   int64
		kind        string
		planSlug    string
		planID      int64
		amountCents int64
		currency    string
		provider    string
		metadataRaw string
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a pending top-up or subscription order",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if accountID <= 0 {
				return errors.New("--account is required")
			}
			if kind != "topup" && kind != "subscription" {
				return errors.New("--kind must be topup or subscription")
			}
			metadata := "{}"
			if strings.TrimSpace(metadataRaw) != "" {
				var v any
				if err := json.Unmarshal([]byte(metadataRaw), &v); err != nil {
					return fmt.Errorf("--metadata must be valid JSON: %w", err)
				}
				raw, _ := json.Marshal(v)
				metadata = string(raw)
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := a.Store.GetAccount(ctx, accountID); err != nil {
				return err
			}
			order := store.Order{
				AccountID:   accountID,
				Kind:        kind,
				AmountCents: amountCents,
				Currency:    strings.TrimSpace(currency),
				Provider:    strings.TrimSpace(provider),
				Metadata:    metadata,
			}
			switch kind {
			case "topup":
				if amountCents <= 0 {
					return errors.New("--amount-cents must be greater than 0 for top-up orders")
				}
			case "subscription":
				var plan *store.Plan
				if planID > 0 {
					plan, err = a.Store.GetPlan(ctx, planID)
				} else if planSlug != "" {
					plan, err = a.Store.GetPlanBySlug(ctx, planSlug)
				} else {
					return errors.New("--plan or --plan-id is required for subscription orders")
				}
				if err != nil {
					return err
				}
				if plan.Status != "active" {
					return errors.New("cannot create an order for an archived plan")
				}
				order.PlanID = plan.ID
				if order.AmountCents == 0 {
					order.AmountCents = plan.PriceCents
				}
				if order.Currency == "" {
					order.Currency = plan.Currency
				}
			}
			created, err := a.Store.CreateOrder(ctx, order)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(orderToCLI(&created), "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(raw))
			return nil
		},
	}
	cmd.Flags().Int64Var(&accountID, "account", 0, "account id")
	cmd.Flags().StringVar(&kind, "kind", "topup", "order kind: topup or subscription")
	cmd.Flags().StringVar(&planSlug, "plan", "", "plan slug for subscription orders")
	cmd.Flags().Int64Var(&planID, "plan-id", 0, "plan id for subscription orders")
	cmd.Flags().Int64Var(&amountCents, "amount-cents", 0, "order amount in the smallest currency unit")
	cmd.Flags().StringVar(&currency, "currency", "", "ISO currency code, e.g. PLN")
	cmd.Flags().StringVar(&provider, "provider", "", "payment provider name")
	cmd.Flags().StringVar(&metadataRaw, "metadata", "", "JSON metadata stored with the order")
	return cmd
}

func newOrdersListCmd() *cobra.Command {
	var accountID int64
	var status string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List orders",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if status != "" && !store.ValidOrderStatus(status) {
				return errors.New("--status must be pending, paid, failed, canceled or expired")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			orders, err := a.Store.ListOrders(ctx, accountID, status)
			if err != nil {
				return err
			}
			if asJSON {
				out := make([]cliOrderResponse, 0, len(orders))
				for i := range orders {
					out = append(out, orderToCLI(&orders[i]))
				}
				raw, err := json.MarshalIndent(out, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tACCOUNT\tKIND\tPLAN\tAMOUNT\tCURRENCY\tSTATUS\tPROVIDER")
			for _, o := range orders {
				amount := fmt.Sprintf("%d", o.AmountCents)
				plan := ""
				if o.PlanID > 0 {
					plan = strconv.FormatInt(o.PlanID, 10)
				}
				fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
					o.ID, o.AccountID, o.Kind, plan, amount, o.Currency, o.Status, o.Provider)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().Int64Var(&accountID, "account", 0, "only orders of this account id")
	cmd.Flags().StringVar(&status, "status", "", "only orders with this status")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON instead of a table")
	return cmd
}

func newOrdersShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show an order as JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "order")
			if err != nil {
				return err
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			order, err := a.Store.GetOrder(ctx, id)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(orderToCLI(order), "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(raw))
			return nil
		},
	}
}

func newOrdersUpdateCmd() *cobra.Command {
	var status, providerRef string
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Transition a pending order (paid, failed, canceled, expired)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "order")
			if err != nil {
				return err
			}
			if status == "" && providerRef == "" {
				return errors.New("set --status and/or --provider-ref")
			}
			if status != "" && (status == "pending" || !store.ValidOrderStatus(status)) {
				return errors.New("--status must be paid, failed, canceled or expired")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			updated, err := a.Store.UpdateOrder(ctx, id, status, strings.TrimSpace(providerRef), "")
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(orderToCLI(&updated), "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(raw))
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "new status: paid, failed, canceled or expired")
	cmd.Flags().StringVar(&providerRef, "provider-ref", "", "external payment reference")
	return cmd
}

// --- alerts ---

func newAlertsCmd() *cobra.Command {
	var accountID int64
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "alerts",
		Short: "List billing alerts",
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List billing alerts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			alerts, err := a.Store.ListAlerts(ctx, accountID)
			if err != nil {
				return err
			}
			if asJSON {
				raw, err := json.MarshalIndent(alerts, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
			if len(alerts) == 0 {
				fmt.Println("No billing alerts.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tACCOUNT\tKIND\tTIME\tMESSAGE")
			for _, al := range alerts {
				fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%s\n",
					al.ID, al.AccountID, al.Kind, al.TS.Local().Format(time.RFC3339), al.Message)
			}
			return tw.Flush()
		},
	}
	list.Flags().Int64Var(&accountID, "account", 0, "only alerts of this account id")
	list.Flags().BoolVar(&asJSON, "json", false, "print JSON instead of a table")
	cmd.AddCommand(list)
	return cmd
}
