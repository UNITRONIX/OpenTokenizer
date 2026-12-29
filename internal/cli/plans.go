package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func newPlansCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plans",
		Short: "Manage subscription plans (stored in the database)",
	}
	cmd.AddCommand(
		newPlansCreateCmd(),
		newPlansListCmd(),
		newPlansUpdateCmd(),
		newPlansArchiveCmd(),
		newPlansDeleteCmd(),
	)
	return cmd
}

func validatePlanCLI(period, basis, overage string, tokenQuota, allowanceMicros int64) error {
	switch period {
	case "monthly", "yearly":
	default:
		return errors.New("--period must be monthly or yearly")
	}
	switch basis {
	case "tokens":
		if tokenQuota <= 0 {
			return errors.New("--token-quota must be greater than 0 for tokens plans")
		}
	case "credits":
		if allowanceMicros <= 0 {
			return errors.New("--credit-allowance must be greater than 0 for credits plans")
		}
	default:
		return errors.New("--basis must be tokens or credits")
	}
	switch overage {
	case "block", "fallback":
	default:
		return errors.New("--overage must be block or fallback")
	}
	return nil
}

func newPlansCreateCmd() *cobra.Command {
	var (
		slug, name, description, period, basis, overage, creditAllowance, currency string
		tokenQuota, priceCents                                                     int64
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a subscription plan",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(slug) == "" || strings.TrimSpace(name) == "" {
				return errors.New("--slug and --name are required")
			}
			var allowance int64
			if strings.TrimSpace(creditAllowance) != "" {
				p, err := config.ParsePrice(creditAllowance)
				if err != nil {
					return fmt.Errorf("--credit-allowance: %w", err)
				}
				allowance = int64(p)
			}
			if err := validatePlanCLI(period, basis, overage, tokenQuota, allowance); err != nil {
				return err
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			plan, err := a.Store.CreatePlan(ctx, store.Plan{
				Slug:                  strings.TrimSpace(slug),
				Name:                  strings.TrimSpace(name),
				Description:           description,
				Period:                period,
				Basis:                 basis,
				TokenQuota:            tokenQuota,
				CreditAllowanceMicros: allowance,
				Overage:               overage,
				PriceCents:            priceCents,
				Currency:              strings.TrimSpace(currency),
			})
			if err != nil {
				return err
			}
			fmt.Printf("Plan created: id=%d slug=%s status=%s\n", plan.ID, plan.Slug, plan.Status)
			return nil
		},
	}
	cmd.Flags().StringVar(&slug, "slug", "", "unique plan slug, e.g. starter")
	cmd.Flags().StringVar(&name, "name", "", "plan display name")
	cmd.Flags().StringVar(&description, "description", "", "plan description")
	cmd.Flags().StringVar(&period, "period", "monthly", "billing period: monthly or yearly")
	cmd.Flags().StringVar(&basis, "basis", "", "allowance basis: tokens or credits")
	cmd.Flags().StringVar(&overage, "overage", "block", "behaviour after the allowance is used up: block or fallback")
	cmd.Flags().Int64Var(&tokenQuota, "token-quota", 0, "token allowance per period (tokens basis)")
	cmd.Flags().StringVar(&creditAllowance, "credit-allowance", "", "credit allowance per period, e.g. 50 (credits basis)")
	cmd.Flags().Int64Var(&priceCents, "price-cents", 0, "informational price in minor currency units (for future payments)")
	cmd.Flags().StringVar(&currency, "currency", "", "informational currency code, e.g. PLN")
	return cmd
}

func formatPlanLimit(p store.Plan) string {
	if p.Basis == "credits" {
		return config.Price(p.CreditAllowanceMicros).String() + " credits"
	}
	return fmt.Sprintf("%d tokens", p.TokenQuota)
}

func newPlansListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List subscription plans",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			plans, err := a.Store.ListPlans(ctx, true)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSLUG\tNAME\tSTATUS\tPERIOD\tBASIS\tALLOWANCE\tOVERAGE")
			for _, p := range plans {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					p.ID, p.Slug, p.Name, p.Status, p.Period, p.Basis, formatPlanLimit(p), p.Overage)
			}
			return tw.Flush()
		},
	}
}

func newPlansUpdateCmd() *cobra.Command {
	var (
		slug, name, description, status, period, basis, overage, creditAllowance, currency string
		tokenQuota, priceCents                                                             int64
	)
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a subscription plan",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "plan")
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
			existing, err := a.Store.GetPlan(ctx, id)
			if err != nil {
				return err
			}
			updated := *existing
			u := store.PlanUpdate{}
			applyStr := func(flag string, v string, dst *string) *string {
				if !cmd.Flags().Changed(flag) {
					return nil
				}
				t := strings.TrimSpace(v)
				*dst = t
				return &t
			}
			u.Slug = applyStr("slug", slug, &updated.Slug)
			u.Name = applyStr("name", name, &updated.Name)
			if cmd.Flags().Changed("description") {
				updated.Description = description
				u.Description = &description
			}
			u.Status = applyStr("status", status, &updated.Status)
			u.Period = applyStr("period", period, &updated.Period)
			u.Basis = applyStr("basis", basis, &updated.Basis)
			u.Overage = applyStr("overage", overage, &updated.Overage)
			u.Currency = applyStr("currency", currency, &updated.Currency)
			if cmd.Flags().Changed("token-quota") {
				updated.TokenQuota = tokenQuota
				u.TokenQuota = &tokenQuota
			}
			if cmd.Flags().Changed("price-cents") {
				updated.PriceCents = priceCents
				u.PriceCents = &priceCents
			}
			if cmd.Flags().Changed("credit-allowance") {
				p, err := config.ParsePrice(creditAllowance)
				if err != nil {
					return fmt.Errorf("--credit-allowance: %w", err)
				}
				v := int64(p)
				updated.CreditAllowanceMicros = v
				u.CreditAllowanceMicros = &v
			}
			if err := validatePlanCLI(updated.Period, updated.Basis, updated.Overage, updated.TokenQuota, updated.CreditAllowanceMicros); err != nil {
				return err
			}
			ok, err := a.Store.UpdatePlan(ctx, id, u)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("plan %d not found", id)
			}
			fmt.Printf("Plan %d updated.\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&slug, "slug", "", "new slug")
	cmd.Flags().StringVar(&name, "name", "", "new display name")
	cmd.Flags().StringVar(&description, "description", "", "new description")
	cmd.Flags().StringVar(&status, "status", "", "active or archived")
	cmd.Flags().StringVar(&period, "period", "", "monthly or yearly")
	cmd.Flags().StringVar(&basis, "basis", "", "tokens or credits")
	cmd.Flags().StringVar(&overage, "overage", "", "block or fallback")
	cmd.Flags().Int64Var(&tokenQuota, "token-quota", 0, "token allowance per period")
	cmd.Flags().StringVar(&creditAllowance, "credit-allowance", "", "credit allowance per period")
	cmd.Flags().Int64Var(&priceCents, "price-cents", 0, "informational price in minor currency units")
	cmd.Flags().StringVar(&currency, "currency", "", "informational currency code")
	return cmd
}

func newPlansArchiveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "archive <id>",
		Short: "Archive a plan (no new subscriptions, existing ones keep working)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "plan")
			if err != nil {
				return err
			}
			status := "archived"
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ok, err := a.Store.UpdatePlan(ctx, id, store.PlanUpdate{Status: &status})
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("plan %d not found", id)
			}
			fmt.Printf("Plan %d archived.\n", id)
			return nil
		},
	}
}

func newPlansDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a plan without subscriptions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "plan")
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
			ok, err := a.Store.DeletePlan(ctx, id)
			if err != nil {
				if errors.Is(err, store.ErrPlanInUse) {
					return fmt.Errorf("plan %d has subscriptions; archive it instead", id)
				}
				return err
			}
			if !ok {
				return fmt.Errorf("plan %d not found", id)
			}
			fmt.Printf("Plan %d deleted.\n", id)
			return nil
		},
	}
}

func newSubscriptionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "subscriptions",
		Short: "Manage account subscriptions",
	}
	cmd.AddCommand(
		newSubscriptionsAssignCmd(),
		newSubscriptionsListCmd(),
		newSubscriptionsShowCmd(),
		newSubscriptionsCancelCmd(),
	)
	return cmd
}

func newSubscriptionsAssignCmd() *cobra.Command {
	var autoRenew bool
	cmd := &cobra.Command{
		Use:   "assign <account-id> <plan-slug>",
		Short: "Assign a plan to an account",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			accountID, err := parseIDArg(args[0], "account")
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
			if _, err := a.Store.GetAccount(ctx, accountID); err != nil {
				return err
			}
			plan, err := a.Store.GetPlanBySlug(ctx, args[1])
			if err != nil {
				return err
			}
			if plan.Status != "active" {
				return fmt.Errorf("plan %q is archived", plan.Slug)
			}
			start := time.Now().UTC()
			end := store.AddPeriod(plan.Period, start)
			sub, err := a.Store.CreateSubscription(ctx, accountID, plan.ID, autoRenew, start, end)
			if err != nil {
				return err
			}
			fmt.Printf("Subscription %d assigned: account=%d plan=%s period=%s..%s\n",
				sub.ID, accountID, plan.Slug, start.Format(time.RFC3339), end.Format(time.RFC3339))
			return nil
		},
	}
	cmd.Flags().BoolVar(&autoRenew, "auto-renew", true, "renew the period automatically")
	return cmd
}

func newSubscriptionsListCmd() *cobra.Command {
	var accountID int64
	var status string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List subscriptions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			subs, err := a.Store.ListSubscriptions(ctx, accountID, status)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tACCOUNT\tPLAN\tSTATUS\tAUTO RENEW\tPERIOD START\tPERIOD END")
			for _, sub := range subs {
				planSlug := strconv.FormatInt(sub.PlanID, 10)
				if p, err := a.Store.GetPlan(ctx, sub.PlanID); err == nil {
					planSlug = p.Slug
				}
				fmt.Fprintf(tw, "%d\t%d\t%s\t%s\t%t\t%s\t%s\n",
					sub.ID, sub.AccountID, planSlug, sub.Status, sub.AutoRenew,
					sub.CurrentPeriodStart.Format(time.RFC3339), sub.CurrentPeriodEnd.Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().Int64Var(&accountID, "account", 0, "filter by account id")
	cmd.Flags().StringVar(&status, "status", "", "filter by status: active, canceled or expired")
	return cmd
}

func newSubscriptionsShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <account-id>",
		Short: "Show the active subscription and its usage for an account",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			accountID, err := parseIDArg(args[0], "account")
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
			sub, err := a.Store.GetActiveSubscription(ctx, accountID)
			if err != nil {
				return err
			}
			if sub == nil {
				fmt.Printf("Account %d has no active subscription.\n", accountID)
				return nil
			}
			sub, err = a.Store.RefreshSubscription(ctx, sub.ID, time.Now().UTC())
			if err != nil {
				return err
			}
			plan, err := a.Store.GetPlan(ctx, sub.PlanID)
			if err != nil {
				return err
			}
			tokens, cost, err := a.Store.PeriodUsage(ctx, accountID, sub.CurrentPeriodStart, sub.CurrentPeriodEnd)
			if err != nil {
				return err
			}
			fmt.Printf("Subscription %d: plan=%s status=%s auto_renew=%t\n", sub.ID, plan.Slug, sub.Status, sub.AutoRenew)
			fmt.Printf("Period: %s .. %s\n", sub.CurrentPeriodStart.Format(time.RFC3339), sub.CurrentPeriodEnd.Format(time.RFC3339))
			if plan.Basis == "credits" {
				remaining := plan.CreditAllowanceMicros - cost
				if remaining < 0 {
					remaining = 0
				}
				fmt.Printf("Credits used: %s / %s %s (remaining %s)\n",
					config.Price(cost).String(), config.Price(plan.CreditAllowanceMicros).String(), unitPlural(a.Cfg),
					config.Price(remaining).String())
			} else {
				remaining := plan.TokenQuota - tokens
				if remaining < 0 {
					remaining = 0
				}
				fmt.Printf("Tokens used: %d / %d (remaining %d)\n", tokens, plan.TokenQuota, remaining)
			}
			fmt.Printf("Overage policy: %s\n", plan.Overage)
			return nil
		},
	}
}

func newSubscriptionsCancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel an active subscription immediately",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "subscription")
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
			ok, err := a.Store.CancelSubscription(ctx, id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("subscription %d was not found or is not active", id)
			}
			fmt.Printf("Subscription %d canceled.\n", id)
			return nil
		},
	}
}
