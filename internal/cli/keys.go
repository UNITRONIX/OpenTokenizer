package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/app"
	"github.com/UNITRONIX/OpenTokenizer/internal/auth"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func newKeysCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "Manage API keys",
	}
	cmd.AddCommand(newKeysCreateCmd(), newKeysListCmd(), newKeysRevokeCmd())
	return cmd
}

// openApp loads the config and opens the storage with a silent logger; CLI
// administrative commands do not talk to the AI providers.
func openApp(cmd *cobra.Command) (*app.App, error) {
	cfg, err := config.Load(configPath(cmd))
	if err != nil {
		return nil, err
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return app.Build(cfg, logger)
}

func newKeysCreateCmd() *cobra.Command {
	var name, scopesRaw string
	var accountID int64
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new API key (the key is shown only once)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("--name is required")
			}
			scopes, err := auth.ParseScopes(scopesRaw)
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
			if accountID > 0 {
				if _, err := a.Store.GetAccount(ctx, accountID); err != nil {
					return err
				}
			}
			plain, prefix, hash, err := auth.GenerateKey()
			if err != nil {
				return err
			}
			k, err := a.Store.CreateKey(ctx, name, prefix, hash, scopes, accountID)
			if err != nil {
				return err
			}
			fmt.Printf("API key created: id=%d name=%q scopes=%s account=%d\n", k.ID, k.Name, auth.JoinScopes(k.Scopes), k.AccountID)
			fmt.Printf("Key: %s\n", plain)
			fmt.Println("Store it now — it will not be shown again.")
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "human readable key name, e.g. discord-bot")
	cmd.Flags().StringVar(&scopesRaw, "scopes", auth.JoinScopes([]string{auth.ScopeChat, auth.ScopeModelsRead}),
		"comma-separated scopes: chat, models:read, admin")
	cmd.Flags().Int64Var(&accountID, "account", 0, "bind the key to this account id (billed account usage)")
	return cmd
}

func newKeysListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List API keys",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			keys, err := a.Store.ListKeys(ctx)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tPREFIX\tSCOPES\tACCOUNT\tCREATED\tSTATUS")
			for _, k := range keys {
				status := "active"
				if k.RevokedAt != nil {
					status = "revoked"
				}
				account := "-"
				if k.AccountID > 0 {
					account = strconv.FormatInt(k.AccountID, 10)
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
					k.ID, k.Name, k.Prefix, auth.JoinScopes(k.Scopes), account,
					k.CreatedAt.Local().Format(time.RFC3339), status)
			}
			return tw.Flush()
		},
	}
}

func newKeysRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "Revoke an API key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid key id %q", args[0])
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ok, err := a.Store.RevokeKey(ctx, id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("key %d was not found or is already revoked", id)
			}
			fmt.Printf("Key %d revoked.\n", id)
			return nil
		},
	}
}
