package cli

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/UNITRONIX/OpenTokenizer/internal/api"
	"github.com/UNITRONIX/OpenTokenizer/internal/app"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

func newServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Start the OpenTokenizer API server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(configPath(cmd))
			if err != nil {
				return err
			}
			logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
			a, err := app.Build(cfg, logger)
			if err != nil {
				return err
			}
			defer a.Close()

			srv := api.New(cfg, a.Catalog, a.Providers, a.MCP, a.Store, logger)
			stopWorker := srv.StartBillingWorker(context.Background())
			defer stopWorker()
			httpSrv := &http.Server{
				Addr:              cfg.Server.Listen,
				Handler:           srv.Handler(),
				ReadHeaderTimeout: 10 * time.Second,
			}

			go func() {
				for name, p := range a.Providers {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					err := p.Health(ctx)
					cancel()
					if err != nil {
						logger.Warn("provider is not reachable at startup", "provider", name, "err", err)
					} else {
						logger.Info("provider reachable", "provider", name)
					}
				}
			}()

			errCh := make(chan error, 1)
			go func() { errCh <- httpSrv.ListenAndServe() }()

			logger.Info("openetokenizer started",
				"listen", cfg.Server.Listen,
				"auth_mode", cfg.Auth.Mode,
				"models", a.Catalog.Len(),
				"providers", len(a.Providers),
			)

			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
			select {
			case err := <-errCh:
				if err != nil && !errors.Is(err, http.ErrServerClosed) {
					return err
				}
				return nil
			case sig := <-sigCh:
				logger.Info("shutting down", "signal", sig.String())
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				return httpSrv.Shutdown(ctx)
			}
		},
	}
}
