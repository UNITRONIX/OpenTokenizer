package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/catalog"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/provider"
)

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Configuration commands",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "validate",
		Short: "Validate the configuration file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(configPath(cmd))
			if err != nil {
				return err
			}
			fmt.Printf("Config OK: %d provider(s), %d model(s), %d MCP server(s)\n",
				len(cfg.Providers), len(cfg.Models), len(cfg.MCPServers))
			return nil
		},
	})
	return cmd
}

func newModelsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models",
		Short: "Model catalog commands",
	}
	cmd.AddCommand(newModelsListCmd(), newModelsDetectCmd(),
		newModelsCreateCmd(), newModelsUpdateCmd(), newModelsDeleteCmd())
	return cmd
}

func newModelsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the models published by this instance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tBASED ON\tPROVIDER\tUPSTREAM MODEL\tCONTEXT\tTHINKING")
			for _, m := range a.Catalog.List() {
				thinking := "-"
				if names := catalog.ModeNames(m.Thinking); len(names) > 0 {
					thinking = fmt.Sprintf("%s (default: %s)", strings.Join(names, ", "), m.Thinking.Default)
				}
				based := "-"
				if m.BasedOn != "" {
					based = m.BasedOn
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", m.ID, based, m.Provider, m.UpstreamModel, m.ContextWindow, thinking)
			}
			return tw.Flush()
		},
	}
}

func newModelsDetectCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "detect",
		Short: "Ask the configured engines which models they actually serve",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(configPath(cmd))
			if err != nil {
				return err
			}
			models, err := cfg.ResolveModels()
			if err != nil {
				return err
			}
			problems := 0
			for _, pc := range cfg.Providers {
				fmt.Printf("Provider %s (%s):\n", pc.Name, pc.URL)
				p, err := provider.New(pc)
				if err != nil {
					fmt.Printf("  ERROR: %v\n", err)
					problems++
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				names, err := p.ListModels(ctx)
				cancel()
				if err != nil {
					fmt.Printf("  ERROR: %v\n", err)
					problems++
					continue
				}
				sort.Strings(names)
				detected := make(map[string]bool, len(names))
				for _, name := range names {
					detected[name] = true
					var published []string
					for _, m := range models {
						if m.Provider == pc.Name && m.UpstreamModel == name {
							published = append(published, m.ID)
						}
					}
					if len(published) > 0 {
						fmt.Printf("  %-40s published as %s\n", name, strings.Join(published, ", "))
					} else {
						fmt.Printf("  %-40s not published (add a models: entry to expose it)\n", name)
					}
				}
				for _, m := range models {
					if m.Provider == pc.Name && !detected[m.UpstreamModel] {
						fmt.Printf("  %-40s WARNING: model %q is configured but the provider does not report it\n", m.UpstreamModel, m.ID)
						problems++
					}
				}
			}
			if problems > 0 {
				return fmt.Errorf("detection reported %d problem(s)", problems)
			}
			return nil
		},
	}
}
