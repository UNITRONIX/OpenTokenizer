package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

const cliStorageTimeout = 5 * time.Second

type modelOverrideFlags struct {
	id                string
	basedOn           string
	displayName       string
	systemPrompt      string
	clearSystemPrompt bool
	inheritPrompt     bool
	temperature       float64
	topP              float64
	maxTokens         int
	mcp               []string
	noMCP             bool
	fromFile          string
}

func addModelOverrideFlags(cmd *cobra.Command, f *modelOverrideFlags, forCreate bool) {
	if forCreate {
		cmd.Flags().StringVar(&f.id, "id", "", "id of the new model")
		cmd.Flags().StringVar(&f.fromFile, "from-file", "", "YAML or JSON file with the model definition")
	} else {
		cmd.Flags().BoolVar(&f.clearSystemPrompt, "clear-system-prompt", false, "remove the system prompt override")
	}
	cmd.Flags().StringVar(&f.basedOn, "based-on", "", "base model id")
	cmd.Flags().StringVar(&f.displayName, "display-name", "", "human readable name")
	cmd.Flags().StringVar(&f.systemPrompt, "system-prompt", "", "system prompt override")
	cmd.Flags().BoolVar(&f.inheritPrompt, "inherit-system-prompt", true, "inherit the global system prompt (use --inherit-system-prompt=false to disable)")
	cmd.Flags().Float64Var(&f.temperature, "temperature", 0, "default generation temperature (0-2)")
	cmd.Flags().Float64Var(&f.topP, "top-p", 0, "default generation top_p (greater than 0, at most 1)")
	cmd.Flags().IntVar(&f.maxTokens, "max-tokens", 0, "default generation max_tokens")
	cmd.Flags().StringSliceVar(&f.mcp, "mcp", nil, "MCP servers attached to the model (comma-separated)")
	cmd.Flags().BoolVar(&f.noMCP, "no-mcp", false, "disable all MCP servers for the model")
}

func applyModelFlags(cmd *cobra.Command, spec *config.ModelConfig, f *modelOverrideFlags) error {
	changed := cmd.Flags().Changed
	if changed("mcp") && changed("no-mcp") {
		return fmt.Errorf("use either --mcp or --no-mcp, not both")
	}
	if changed("id") {
		spec.ID = f.id
	}
	if changed("based-on") {
		spec.BasedOn = f.basedOn
	}
	if changed("display-name") {
		spec.DisplayName = f.displayName
	}
	if changed("system-prompt") {
		p := f.systemPrompt
		spec.SystemPrompt = &p
	}
	if changed("clear-system-prompt") && f.clearSystemPrompt {
		spec.SystemPrompt = nil
	}
	if changed("inherit-system-prompt") {
		v := f.inheritPrompt
		spec.InheritSystemPrompt = &v
	}
	if changed("temperature") || changed("top-p") || changed("max-tokens") {
		if spec.Generation == nil {
			spec.Generation = &config.GenerationConfig{}
		}
		if changed("temperature") {
			v := f.temperature
			spec.Generation.Temperature = &v
		}
		if changed("top-p") {
			v := f.topP
			spec.Generation.TopP = &v
		}
		if changed("max-tokens") {
			v := f.maxTokens
			spec.Generation.MaxTokens = &v
		}
	}
	if changed("no-mcp") && f.noMCP {
		spec.MCP = []string{}
	}
	if changed("mcp") {
		spec.MCP = append([]string{}, f.mcp...)
	}
	return nil
}

func newModelsCreateCmd() *cobra.Command {
	var f modelOverrideFlags
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a custom model derived from an existing model",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var spec config.ModelConfig
			if f.fromFile != "" {
				data, err := os.ReadFile(f.fromFile)
				if err != nil {
					return fmt.Errorf("read %s: %w", f.fromFile, err)
				}
				spec, err = config.ParseModelSpec(data)
				if err != nil {
					return err
				}
			}
			if err := applyModelFlags(cmd, &spec, &f); err != nil {
				return err
			}
			if spec.ID == "" {
				return fmt.Errorf("--id is required")
			}
			if spec.BasedOn == "" {
				return fmt.Errorf("--based-on is required")
			}

			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()

			resolved, err := a.Catalog.CreateCustom(spec)
			if err != nil {
				return err
			}
			payload, err := json.Marshal(spec)
			if err != nil {
				_ = a.Catalog.DeleteCustom(spec.ID)
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), cliStorageTimeout)
			defer cancel()
			if _, err := a.Store.CreateCustomModel(ctx, spec.ID, spec.BasedOn, string(payload)); err != nil {
				_ = a.Catalog.DeleteCustom(spec.ID)
				return err
			}
			fmt.Printf("Custom model %q created (based on %s, provider %s, upstream %s).\n",
				resolved.ID, resolved.BasedOn, resolved.Provider, resolved.UpstreamModel)
			return nil
		},
	}
	addModelOverrideFlags(cmd, &f, true)
	return cmd
}

func newModelsUpdateCmd() *cobra.Command {
	var f modelOverrideFlags
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update overrides of a custom model",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()

			ctx, cancel := context.WithTimeout(context.Background(), cliStorageTimeout)
			defer cancel()
			rec, err := a.Store.GetCustomModel(ctx, id)
			if err != nil {
				return err
			}
			if rec == nil {
				return fmt.Errorf("custom model %q not found (only custom models created at runtime can be updated)", id)
			}
			var spec config.ModelConfig
			if err := json.Unmarshal([]byte(rec.Spec), &spec); err != nil {
				return fmt.Errorf("custom model %q: invalid stored spec: %w", id, err)
			}
			spec.ID = id
			spec.BasedOn = rec.Base
			if err := applyModelFlags(cmd, &spec, &f); err != nil {
				return err
			}

			resolved, err := a.Catalog.UpdateCustom(id, spec)
			if err != nil {
				return err
			}
			payload, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			ok, err := a.Store.UpdateCustomModel(ctx, id, spec.BasedOn, string(payload))
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("custom model %q is missing from the database", id)
			}
			fmt.Printf("Custom model %q updated (based on %s, provider %s, upstream %s).\n",
				resolved.ID, resolved.BasedOn, resolved.Provider, resolved.UpstreamModel)
			return nil
		},
	}
	addModelOverrideFlags(cmd, &f, false)
	return cmd
}

func newModelsDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a custom model",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()

			if err := a.Catalog.DeleteCustom(id); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), cliStorageTimeout)
			defer cancel()
			if _, err := a.Store.DeleteCustomModel(ctx, id); err != nil {
				return err
			}
			fmt.Printf("Custom model %q deleted.\n", id)
			return nil
		},
	}
}
