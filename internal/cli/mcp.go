package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/mcp"
)

func newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP tool server commands",
	}
	var jsonOut bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List configured MCP servers with their status and tools",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			defer a.Close()

			type toolOut struct {
				Name        string `json:"name"`
				Description string `json:"description,omitempty"`
			}
			type serverOut struct {
				Name        string    `json:"name"`
				Description string    `json:"description,omitempty"`
				Transport   string    `json:"transport"`
				Status      string    `json:"status"`
				Tools       []toolOut `json:"tools"`
			}
			if a.MCP == nil || a.MCP.Empty() {
				if jsonOut {
					return json.NewEncoder(os.Stdout).Encode(map[string]any{"servers": []serverOut{}})
				}
				fmt.Println("No MCP servers configured.")
				return nil
			}

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			statuses := a.MCP.Statuses(ctx)
			tools, err := a.MCP.Tools(ctx, a.MCP.Names())
			if err != nil {
				return err
			}
			toolsByServer := map[string][]mcp.Tool{}
			for _, t := range tools {
				toolsByServer[t.Server] = append(toolsByServer[t.Server], t)
			}

			if jsonOut {
				out := make([]serverOut, 0)
				for _, srv := range a.MCP.Servers() {
					entry := serverOut{
						Name:        srv.Name,
						Description: srv.Description,
						Transport:   srv.Transport,
						Status:      statuses[srv.Name],
						Tools:       []toolOut{},
					}
					for _, t := range toolsByServer[srv.Name] {
						entry.Tools = append(entry.Tools, toolOut{Name: t.Name, Description: t.Description})
					}
					out = append(out, entry)
				}
				return json.NewEncoder(os.Stdout).Encode(map[string]any{"servers": out})
			}

			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "SERVER\tTRANSPORT\tSTATUS\tTOOLS")
			for _, srv := range a.MCP.Servers() {
				names := make([]string, 0)
				for _, t := range toolsByServer[srv.Name] {
					names = append(names, t.Name)
				}
				listed := "-"
				if len(names) > 0 {
					listed = strings.Join(names, ", ")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", srv.Name, srv.Transport, statuses[srv.Name], listed)
			}
			return tw.Flush()
		},
	}
	list.Flags().BoolVar(&jsonOut, "json", false, "output JSON")
	cmd.AddCommand(list)
	return cmd
}
