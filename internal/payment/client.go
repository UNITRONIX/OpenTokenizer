package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/config"
)

const defaultPluginTimeout = 20 * time.Second

// ProviderClient talks to one out-of-process payment plugin.
type ProviderClient struct {
	cfg    config.PaymentProviderConfig
	client *http.Client
}

func NewProviderClient(cfg config.PaymentProviderConfig, client *http.Client) *ProviderClient {
	if client == nil {
		client = &http.Client{Timeout: defaultPluginTimeout}
	}
	return &ProviderClient{cfg: cfg, client: client}
}

func (p *ProviderClient) Name() string     { return p.cfg.Name }
func (p *ProviderClient) Title() string    { return p.cfg.Title }
func (p *ProviderClient) Currency() string { return p.cfg.Currency }

func (p *ProviderClient) newRequest(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	url := strings.TrimRight(p.cfg.URL, "/") + path
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	for k, v := range p.cfg.Headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (p *ProviderClient) do(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := p.newRequest(ctx, method, path, body)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("payment plugin %q: %w", p.cfg.Name, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("payment plugin %q: read response: %w", p.cfg.Name, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &PluginError{Status: resp.StatusCode, Message: pluginErrorMessage(data)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return &PluginError{Status: resp.StatusCode, Message: "invalid JSON response: " + err.Error()}
		}
	}
	return nil
}

func pluginErrorMessage(data []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil {
		if envelope.Error.Message != "" {
			return envelope.Error.Message
		}
		if envelope.Message != "" {
			return envelope.Message
		}
	}
	msg := strings.TrimSpace(string(data))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	if msg == "" {
		msg = "empty error response"
	}
	return msg
}

// Health checks the plugin's GET /v1/health endpoint.
func (p *ProviderClient) Health(ctx context.Context) error {
	return p.do(ctx, http.MethodGet, "/v1/health", nil, nil)
}

// CreateCheckout calls POST /v1/checkouts on the plugin.
func (p *ProviderClient) CreateCheckout(ctx context.Context, reqBody CheckoutRequest) (CheckoutResponse, error) {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return CheckoutResponse{}, err
	}
	var out CheckoutResponse
	if err := p.do(ctx, http.MethodPost, "/v1/checkouts", payload, &out); err != nil {
		return CheckoutResponse{}, err
	}
	if strings.TrimSpace(out.CheckoutURL) == "" {
		return CheckoutResponse{}, &PluginError{Message: "plugin returned an empty checkout_url"}
	}
	return out, nil
}
