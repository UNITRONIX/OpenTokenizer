package paymentplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/payment"
)

const maxPluginBody = 1 << 20

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": msg}})
}

// ForwardNormalized signs a normalized payment event and delivers it to the
// core webhook endpoint. It returns an error when the core does not answer 2xx
// so the payment provider will retry the notification.
func ForwardNormalized(ctx context.Context, client *http.Client, webhookURL, secret string, ev payment.NormalizedEvent) error {
	if strings.TrimSpace(webhookURL) == "" {
		return fmt.Errorf("core webhook URL is not configured")
	}
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("core webhook secret is not configured")
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(payment.SignatureHeader, payment.SignatureHeaderValue(secret, time.Now(), payload))
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("deliver webhook: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("core webhook answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func parseOrderID(raw string) int64 {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}
