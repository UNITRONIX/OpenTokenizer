package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/paymentplugin"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return def
}

func main() {
	listen := flag.String("listen", env("OT_P24_LISTEN", "127.0.0.1:9101"), "listen address")
	apiBase := flag.String("api-base", env("OT_P24_API_BASE", ""), "P24 API base URL (default https://secure.przelewy24.pl)")
	merchantID := flag.Int64("merchant-id", envInt("OT_P24_MERCHANT_ID", 0), "P24 merchantId")
	posID := flag.Int64("pos-id", envInt("OT_P24_POS_ID", 0), "P24 posId (defaults to merchant-id)")
	apiKey := flag.String("api-key", env("OT_P24_API_KEY", ""), "P24 API key (used as Basic auth password and default CRC)")
	crc := flag.String("crc", env("OT_P24_CRC", ""), "P24 CRC key for signatures (defaults to api-key)")
	publicURL := flag.String("public-url", env("OT_P24_PUBLIC_URL", ""), "plugin public base URL for the P24 urlStatus callback")
	coreSecret := flag.String("core-webhook-secret", env("OT_P24_CORE_WEBHOOK_SECRET", ""), "shared secret for signing normalized events to OpenTokenizer")
	coreURL := flag.String("core-webhook-url", env("OT_P24_CORE_WEBHOOK_URL", ""), "default OpenTokenizer webhook URL")
	flag.Parse()

	if *merchantID == 0 || *apiKey == "" || *publicURL == "" || *coreSecret == "" {
		log.Fatal("ot-payment-p24: merchant-id, api-key, public-url and core-webhook-secret are required")
	}
	if *coreURL == "" {
		log.Print("ot-payment-p24: no core-webhook-url configured; the webhook_url sent with each checkout is used")
	}
	handler := paymentplugin.NewP24Handler(paymentplugin.P24Config{
		MerchantID:        *merchantID,
		PosID:             *posID,
		APIKey:            *apiKey,
		CRC:               *crc,
		CoreWebhookSecret: *coreSecret,
		CoreWebhookURL:    *coreURL,
		PublicURL:         *publicURL,
		APIBase:           *apiBase,
	})
	srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("ot-payment-p24 listening on %s", *listen)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
