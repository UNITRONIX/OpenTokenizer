package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

func Execute() int {
	root := newRootCmd()
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	return 0
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "openetokenizer",
		Short:         "Self-hosted gateway for local AI models",
		Long:          "OpenTokenizer exposes local AI models (Ollama, llama.cpp and more) through one modular, OpenAI-compatible API.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().String("config", defaultConfigPath(), "path to the configuration file")
	root.AddCommand(
		newServeCmd(),
		newConfigCmd(),
		newModelsCmd(),
		newKeysCmd(),
		newUsageCmd(),
		newMCPCmd(),
		newAccountsCmd(),
		newGroupsCmd(),
		newPlansCmd(),
		newSubscriptionsCmd(),
		newBillingCmd(),
		newInvoicesCmd(),
		newOrdersCmd(),
		newAlertsCmd(),
		newPaymentsCmd(),
	)
	return root
}

func defaultConfigPath() string {
	if v := os.Getenv("OT_CONFIG"); v != "" {
		return v
	}
	return "config.yaml"
}

func configPath(cmd *cobra.Command) string {
	path, _ := cmd.Flags().GetString("config")
	return path
}
