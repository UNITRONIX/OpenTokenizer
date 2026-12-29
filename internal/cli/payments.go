package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
)

func newPaymentsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "payments",
		Short: "Payment plugins: providers, checkouts, webhook events",
	}
	cmd.AddCommand(
		newPaymentsProvidersCmd(),
		newPaymentsCheckoutCmd(),
		newPaymentsEventsCmd(),
		newPaymentsHealthCmd(),
	)
	return cmd
}

func newPaymentsProvidersCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "providers",
		Short: "List enabled payment providers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			svc := payment.NewService(a.Cfg, a.Store, engine, a.Logger)
			providers := svc.Providers()
			if asJSON {
				out := make([]map[string]any, 0, len(providers))
				for _, p := range providers {
					item := map[string]any{"name": p.Name, "title": p.Title, "currency": p.Currency, "url": p.URL}
					if p.CreditRate != nil {
						item["credits_per_unit"] = p.CreditRate.String()
					}
					out = append(out, item)
				}
				raw, err := json.MarshalIndent(out, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
			if len(providers) == 0 {
				fmt.Println("No payment providers enabled (set payments.enabled and payments.providers).")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tTITLE\tCURRENCY\tCREDITS PER UNIT\tURL")
			for _, p := range providers {
				rate := "-"
				if p.CreditRate != nil {
					rate = p.CreditRate.String()
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Name, p.Title, p.Currency, rate, p.URL)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newPaymentsCheckoutCmd() *cobra.Command {
	var provider, successURL, cancelURL string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "checkout <order-id>",
		Short: "Create a checkout URL for a pending order via a payment plugin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orderID, err := parseIDArg(args[0], "order")
			if err != nil {
				return err
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			svc := payment.NewService(a.Cfg, a.Store, engine, a.Logger)
			order, checkoutURL, err := svc.CreateCheckoutForOrder(ctx, orderID, provider, successURL, cancelURL)
			if err != nil {
				return err
			}
			if asJSON {
				raw, err := json.MarshalIndent(map[string]any{"order": order, "checkout_url": checkoutURL}, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
			fmt.Printf("Order %d (%s, %d cents %s, status %s)\nCheckout URL: %s\n",
				order.ID, order.Kind, order.AmountCents, order.Currency, order.Status, checkoutURL)
			return nil
		},
	}
	cmd.Flags().StringVar(&provider, "provider", "", "payment provider name (defaults to the order provider)")
	cmd.Flags().StringVar(&successURL, "success-url", "", "URL returned to after a successful payment")
	cmd.Flags().StringVar(&cancelURL, "cancel-url", "", "URL returned to after a canceled payment")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newPaymentsEventsCmd() *cobra.Command {
	var orderID int64
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "events",
		Short: "List normalized payment webhook events",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			events, err := a.Store.ListPaymentEvents(ctx, orderID, limit)
			if err != nil {
				return err
			}
			if asJSON {
				raw, err := json.MarshalIndent(events, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
			if len(events) == 0 {
				fmt.Println("No payment events recorded.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tTIME\tPROVIDER\tEVENT\tORDER\tTYPE\tSTATUS\tMESSAGE")
			for _, ev := range events {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n",
					ev.ID, ev.TS.Local().Format(time.RFC3339), ev.Provider, ev.EventID,
					ev.OrderID, ev.Type, ev.Status, ev.Message)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().Int64Var(&orderID, "order", 0, "only events of this order id")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum number of events")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newPaymentsHealthCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "health",
		Short: "Check configured payment plugins",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			svc := payment.NewService(a.Cfg, a.Store, engine, a.Logger)
			statuses := svc.Health(ctx)
			if len(statuses) == 0 {
				fmt.Println("No payment providers enabled.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "PROVIDER\tSTATUS")
			for name, status := range statuses {
				fmt.Fprintf(tw, "%s\t%s\n", name, status)
			}
			return tw.Flush()
		},
	}
}
