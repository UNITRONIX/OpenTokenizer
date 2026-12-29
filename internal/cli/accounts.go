package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/billing"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

func encodeBillingOverride(o *config.BillingOverride) (string, error) {
	if o == nil {
		return "{}", nil
	}
	data, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

type billingFlags struct {
	method               string
	allowNegativeBalance bool
	promptPrice          string
	completionPrice      string
	thinkingPrice        string
	billingFile          string
}

func addBillingFlags(cmd *cobra.Command, f *billingFlags) {
	cmd.Flags().StringVar(&f.method, "method", "", "billing method: free, credits or pay_per_token")
	cmd.Flags().BoolVar(&f.allowNegativeBalance, "allow-negative-balance", false, "allow the credits balance to go negative")
	cmd.Flags().StringVar(&f.promptPrice, "prompt-price", "", "prompt price per 1M tokens, e.g. 0.15")
	cmd.Flags().StringVar(&f.completionPrice, "completion-price", "", "completion price per 1M tokens, e.g. 0.6")
	cmd.Flags().StringVar(&f.thinkingPrice, "thinking-price", "", "thinking price per 1M tokens (defaults to completion)")
	cmd.Flags().StringVar(&f.billingFile, "billing-from-file", "", "YAML/JSON file with billing overrides (billing_method, allow_negative_balance, pricing)")
}

func billingOverride(cmd *cobra.Command, f billingFlags) (*config.BillingOverride, error) {
	var o config.BillingOverride
	if f.billingFile != "" {
		data, err := os.ReadFile(f.billingFile)
		if err != nil {
			return nil, fmt.Errorf("read billing overrides: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(&o); err != nil {
			return nil, fmt.Errorf("parse %s: %w", f.billingFile, err)
		}
	}
	if cmd.Flags().Changed("method") {
		v := strings.TrimSpace(f.method)
		o.BillingMethod = &v
	}
	if cmd.Flags().Changed("allow-negative-balance") {
		v := f.allowNegativeBalance
		o.AllowNegativeBalance = &v
	}
	setPrice := func(flag, raw string, dst **config.Price) error {
		if !cmd.Flags().Changed(flag) {
			return nil
		}
		p, err := config.ParsePrice(raw)
		if err != nil {
			return fmt.Errorf("--%s: %w", flag, err)
		}
		*dst = &p
		return nil
	}
	priceFlagsChanged := cmd.Flags().Changed("prompt-price") || cmd.Flags().Changed("completion-price") || cmd.Flags().Changed("thinking-price")
	if priceFlagsChanged {
		if o.Pricing == nil {
			o.Pricing = &config.PriceOverride{}
		}
		if err := setPrice("prompt-price", f.promptPrice, &o.Pricing.Prompt); err != nil {
			return nil, err
		}
		if err := setPrice("completion-price", f.completionPrice, &o.Pricing.Completion); err != nil {
			return nil, err
		}
		if err := setPrice("thinking-price", f.thinkingPrice, &o.Pricing.Thinking); err != nil {
			return nil, err
		}
	}
	if o.BillingMethod == nil && o.AllowNegativeBalance == nil && o.Pricing == nil {
		return nil, nil
	}
	return &o, nil
}

func parseSignedPrice(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = strings.TrimPrefix(s, "-")
	}
	p, err := config.ParsePrice(s)
	if err != nil {
		return 0, err
	}
	v := int64(p)
	if neg {
		v = -v
	}
	return v, nil
}

func unitPlural(cfg *config.Config) string {
	if cfg != nil && cfg.Billing.Unit.Plural != "" {
		return cfg.Billing.Unit.Plural
	}
	return "Credits"
}

func parseIDArg(arg, label string) (int64, error) {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s id %q", label, arg)
	}
	return id, nil
}

func newAccountsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "accounts",
		Short: "Manage user accounts and credits",
	}
	cmd.AddCommand(
		newAccountsCreateCmd(),
		newAccountsListCmd(),
		newAccountsShowCmd(),
		newAccountsUpdateCmd(),
		newAccountsEnableCmd(true),
		newAccountsEnableCmd(false),
		newAccountsTopupCmd(),
		newAccountsAdjustCmd(),
		newAccountsLedgerCmd(),
		newAccountsLotsCmd(),
	)
	return cmd
}

func newAccountsCreateCmd() *cobra.Command {
	var email, password, name string
	var groupID int64
	var bf billingFlags
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a user account",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			email = strings.TrimSpace(email)
			if email == "" {
				return errors.New("--email is required")
			}
			if err := auth.ValidatePassword(password); err != nil {
				return err
			}
			override, err := billingOverride(cmd, bf)
			if err != nil {
				return err
			}
			spec, err := encodeBillingOverride(override)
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
			if groupID > 0 {
				if _, err := a.Store.GetAccountGroup(ctx, groupID); err != nil {
					return err
				}
			}
			hash, err := auth.HashPassword(password, a.Cfg.Accounts.BcryptCost)
			if err != nil {
				return err
			}
			acct, err := a.Store.CreateAccount(ctx, email, hash, name, spec)
			if err != nil {
				return err
			}
			if groupID > 0 {
				if _, err := a.Store.SetAccountGroup(ctx, acct.ID, groupID); err != nil {
					return err
				}
			}
			fmt.Printf("Account created: id=%d email=%s\n", acct.ID, acct.Email)
			return nil
		},
	}
	cmd.Flags().StringVar(&email, "email", "", "account e-mail address")
	cmd.Flags().StringVar(&password, "password", "", "account password (min 8 characters)")
	cmd.Flags().StringVar(&name, "name", "", "display name")
	cmd.Flags().Int64Var(&groupID, "group", 0, "assign the account to this group id")
	addBillingFlags(cmd, &bf)
	return cmd
}

func newAccountsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List accounts with balances",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			accounts, err := a.Store.ListAccounts(ctx)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tEMAIL\tNAME\tSTATUS\tGROUP\tBALANCE\tCREATED")
			for _, acct := range accounts {
				group := "-"
				if acct.GroupID > 0 {
					group = strconv.FormatInt(acct.GroupID, 10)
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
					acct.ID, acct.Email, acct.DisplayName, acct.Status, group,
					config.Price(acct.BalanceMicros).String(), acct.CreatedAt.Local().Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
}

func newAccountsShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show an account with its effective billing settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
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
			acct, err := a.Store.GetAccount(ctx, id)
			if err != nil {
				return err
			}
			var group *store.AccountGroup
			if acct.GroupID > 0 {
				group, _ = a.Store.GetAccountGroup(ctx, acct.GroupID)
			}
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			settings, err := engine.Effective(acct, group)
			if err != nil {
				return err
			}
			fmt.Printf("Account %d: %s (%s)\n", acct.ID, acct.Email, acct.Status)
			fmt.Printf("Name: %s\n", acct.DisplayName)
			if group != nil {
				fmt.Printf("Group: %d (%s)\n", group.ID, group.Name)
			} else {
				fmt.Println("Group: -")
			}
			fmt.Printf("Balance: %s %s (%d micros)\n", config.Price(acct.BalanceMicros).String(), unitPlural(a.Cfg), acct.BalanceMicros)
			fmt.Printf("Effective method: %s\n", settings.Method)
			fmt.Printf("Allow negative balance: %t\n", settings.AllowNegativeBalance)
			fmt.Printf("Overrides: %s\n", acct.BillingSpec)
			return nil
		},
	}
}

func newAccountsUpdateCmd() *cobra.Command {
	var name string
	var groupID int64
	var bf billingFlags
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an account's name, group or billing overrides",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
			if err != nil {
				return err
			}
			override, err := billingOverride(cmd, bf)
			if err != nil {
				return err
			}
			var spec *string
			if override != nil {
				encoded, err := encodeBillingOverride(override)
				if err != nil {
					return err
				}
				spec = &encoded
			}
			var displayName *string
			if cmd.Flags().Changed("name") {
				displayName = &name
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := a.Store.GetAccount(ctx, id); err != nil {
				return err
			}
			if displayName != nil || spec != nil {
				ok, err := a.Store.UpdateAccount(ctx, id, displayName, nil, nil, spec)
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("account %d not found", id)
				}
			}
			if cmd.Flags().Changed("group") {
				if groupID > 0 {
					if _, err := a.Store.GetAccountGroup(ctx, groupID); err != nil {
						return err
					}
				}
				if _, err := a.Store.SetAccountGroup(ctx, id, groupID); err != nil {
					return err
				}
			}
			fmt.Printf("Account %d updated.\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "new display name")
	cmd.Flags().Int64Var(&groupID, "group", 0, "group id to assign (0 removes the account from its group)")
	addBillingFlags(cmd, &bf)
	return cmd
}

func newAccountsEnableCmd(enable bool) *cobra.Command {
	use := "disable <id>"
	short := "Disable an account (blocks its API keys and sessions)"
	if enable {
		use = "enable <id>"
		short = "Re-enable a disabled account"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
			if err != nil {
				return err
			}
			status := "disabled"
			if enable {
				status = "active"
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ok, err := a.Store.UpdateAccount(ctx, id, nil, &status, nil, nil)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("account %d not found", id)
			}
			if !enable {
				if _, err := a.Store.RevokeAccountSessions(ctx, id); err != nil {
					return err
				}
			}
			fmt.Printf("Account %d is now %s.\n", id, status)
			return nil
		},
	}
}

func newAccountsTopupCmd() *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use:   "topup <id> <amount>",
		Short: "Add credits to an account",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
			if err != nil {
				return err
			}
			amount, err := config.ParsePrice(args[1])
			if err != nil {
				return err
			}
			if amount <= 0 {
				return errors.New("amount must be greater than 0")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			engine := billing.New(a.Cfg, a.Store, a.Logger)
			entry, err := engine.Topup(ctx, id, int64(amount), note, "cli")
			if err != nil {
				return err
			}
			if exp := engine.ResolveTopupExpiry(entry.TS); exp != nil {
				fmt.Printf("Credited %s %s to account %d; balance: %s %s; lot expires: %s\n",
					config.Price(entry.AmountMicros).String(), unitPlural(a.Cfg), id,
					config.Price(entry.BalanceAfterMicros).String(), unitPlural(a.Cfg),
					exp.Local().Format(time.RFC3339))
			} else {
				fmt.Printf("Credited %s %s to account %d; balance: %s %s\n",
					config.Price(entry.AmountMicros).String(), unitPlural(a.Cfg), id,
					config.Price(entry.BalanceAfterMicros).String(), unitPlural(a.Cfg))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "ledger note")
	return cmd
}

func newAccountsLotsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "lots <id>",
		Short: "List an account's credit purchase lots",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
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
			if _, err := a.Store.GetAccount(ctx, id); err != nil {
				return err
			}
			lots, err := a.Store.ListCreditLots(ctx, id)
			if err != nil {
				return err
			}
			if len(lots) == 0 {
				fmt.Println("No credit lots recorded.")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tAMOUNT\tREMAINING\tEXPIRES\tNOTE\tCREATED")
			for _, l := range lots {
				expires := "never"
				if l.ExpiresAt != nil {
					expires = l.ExpiresAt.Local().Format(time.RFC3339)
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n",
					l.ID, config.Price(l.AmountMicros).String(), config.Price(l.RemainingMicros).String(),
					expires, l.Note, l.CreatedAt.Local().Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
}

func newAccountsAdjustCmd() *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use:   "adjust <id> <amount>",
		Short: "Apply a manual signed credit adjustment",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
			if err != nil {
				return err
			}
			amount, err := parseSignedPrice(args[1])
			if err != nil {
				return err
			}
			if amount == 0 {
				return errors.New("amount must not be 0")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			entry, err := a.Store.AdjustCredits(ctx, id, amount, "adjustment", note, "cli")
			if err != nil {
				return err
			}
			fmt.Printf("Adjusted account %d by %s %s; balance: %s %s\n", id,
				config.Price(entry.AmountMicros).String(), unitPlural(a.Cfg),
				config.Price(entry.BalanceAfterMicros).String(), unitPlural(a.Cfg))
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "ledger note")
	return cmd
}

func newAccountsLedgerCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "ledger <id>",
		Short: "Show an account's billing ledger",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "account")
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
			if _, err := a.Store.GetAccount(ctx, id); err != nil {
				return err
			}
			entries, err := a.Store.ListLedger(ctx, id, limit, 0)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tTIME\tKIND\tAMOUNT\tCOST\tBALANCE\tMODEL\tNOTE")
			for _, e := range entries {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					e.ID, e.TS.Local().Format(time.RFC3339), e.Kind,
					config.Price(e.AmountMicros).String(), config.Price(e.CostMicros).String(),
					config.Price(e.BalanceAfterMicros).String(), e.ModelID, e.Note)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum number of entries")
	return cmd
}

func newGroupsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "groups",
		Short: "Manage account groups with shared billing settings",
	}
	cmd.AddCommand(newGroupsCreateCmd(), newGroupsListCmd(), newGroupsUpdateCmd(), newGroupsDeleteCmd())
	return cmd
}

func newGroupsCreateCmd() *cobra.Command {
	var name, description string
	var bf billingFlags
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an account group",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			name = strings.TrimSpace(name)
			if name == "" {
				return errors.New("--name is required")
			}
			override, err := billingOverride(cmd, bf)
			if err != nil {
				return err
			}
			spec, err := encodeBillingOverride(override)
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
			g, err := a.Store.CreateAccountGroup(ctx, name, description, spec)
			if err != nil {
				return err
			}
			fmt.Printf("Group created: id=%d name=%s\n", g.ID, g.Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "group name (unique)")
	cmd.Flags().StringVar(&description, "description", "", "group description")
	addBillingFlags(cmd, &bf)
	return cmd
}

func newGroupsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List account groups",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			groups, err := a.Store.ListAccountGroups(ctx)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tACCOUNTS\tDESCRIPTION\tOVERRIDES")
			for _, g := range groups {
				fmt.Fprintf(tw, "%d\t%s\t%d\t%s\t%s\n", g.ID, g.Name, g.AccountCount, g.Description, g.Spec)
			}
			return tw.Flush()
		},
	}
}

func newGroupsUpdateCmd() *cobra.Command {
	var name, description string
	var bf billingFlags
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an account group",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "group")
			if err != nil {
				return err
			}
			override, err := billingOverride(cmd, bf)
			if err != nil {
				return err
			}
			var spec *string
			if override != nil {
				encoded, err := encodeBillingOverride(override)
				if err != nil {
					return err
				}
				spec = &encoded
			}
			var namePtr, descPtr *string
			if cmd.Flags().Changed("name") {
				v := strings.TrimSpace(name)
				if v == "" {
					return errors.New("--name must not be empty")
				}
				namePtr = &v
			}
			if cmd.Flags().Changed("description") {
				descPtr = &description
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ok, err := a.Store.UpdateAccountGroup(ctx, id, namePtr, descPtr, spec)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("group %d not found", id)
			}
			fmt.Printf("Group %d updated.\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "new group name")
	cmd.Flags().StringVar(&description, "description", "", "new description")
	addBillingFlags(cmd, &bf)
	return cmd
}

func newGroupsDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete an account group (members are detached)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseIDArg(args[0], "group")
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
			ok, err := a.Store.DeleteAccountGroup(ctx, id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("group %d not found", id)
			}
			fmt.Printf("Group %d deleted.\n", id)
			return nil
		},
	}
}
