package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/catalog"
	"github.com/UNITRONIX/OpenTokenizer/internal/config"
	"github.com/UNITRONIX/OpenTokenizer/internal/mcp"
	"github.com/UNITRONIX/OpenTokenizer/internal/provider"
	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

type App struct {
	Cfg       *config.Config
	Catalog   *catalog.Catalog
	Providers map[string]provider.Provider
	MCP       *mcp.Manager
	Store     *store.Store
	Logger    *slog.Logger
}

func Build(cfg *config.Config, logger *slog.Logger) (*App, error) {
	providers := make(map[string]provider.Provider, len(cfg.Providers))
	for _, pc := range cfg.Providers {
		p, err := provider.New(pc)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", pc.Name, err)
		}
		providers[pc.Name] = p
	}
	st, err := store.Open(cfg.Storage.Path)
	if err != nil {
		return nil, fmt.Errorf("open storage: %w", err)
	}

	custom, err := loadCustomModels(st)
	if err != nil {
		st.Close()
		return nil, err
	}
	cat, err := catalog.New(cfg, custom)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("build catalog: %w", err)
	}
	return &App{
		Cfg:       cfg,
		Catalog:   cat,
		Providers: providers,
		MCP:       mcp.NewManager(cfg.MCPServers, logger),
		Store:     st,
		Logger:    logger,
	}, nil
}

func loadCustomModels(st *store.Store) ([]config.ModelConfig, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	records, err := st.ListCustomModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("load custom models: %w", err)
	}
	out := make([]config.ModelConfig, 0, len(records))
	for _, rec := range records {
		var spec config.ModelConfig
		if err := json.Unmarshal([]byte(rec.Spec), &spec); err != nil {
			return nil, fmt.Errorf("custom model %q: invalid stored spec: %w", rec.ID, err)
		}
		spec.ID = rec.ID
		spec.BasedOn = rec.Base
		out = append(out, spec)
	}
	return out, nil
}

func (a *App) Close() error {
	if a.MCP != nil {
		a.MCP.Close()
	}
	return a.Store.Close()
}
