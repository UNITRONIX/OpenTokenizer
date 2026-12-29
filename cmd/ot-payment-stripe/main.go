package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/paymentplugin"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	listen := flag.String("listen", env("OT_STRIPE_LISTEN", "127.0.0.1:9100"), "listen address")
	apiBase := flag.String("api-base", env("OT_STRIPE_API_BASE", ""), "Stripe API base URL (default https://api.stripe.com)")
	secretKey := flag.String("secret-key", env("OT_STRIPE_SECRET_KEY", ""), "Stripe API secret key (sk_...)")
	webhookSecret := flag.String("webhook-secret", env("OT_STRIPE_WEBHOOK_SECRET", ""), "Stripe webhook signing secret (whsec_...)")
	coreSecret := flag.String("core-webhook-secret", env("OT_STRIPE_CORE_WEBHOOK_SECRET", ""), "shared secret for signing normalized events to OpenTokenizer")
	coreURL := flag.String("core-webhook-url", env("OT_STRIPE_CORE_WEBHOOK_URL", ""), "default OpenTokenizer webhook URL")
	flag.Parse()

	if *secretKey == "" || *webhookSecret == "" || *coreSecret == "" {
		log.Fatal("ot-payment-stripe: secret-key, webhook-secret and core-webhook-secret are required")
	}
	if *coreURL == "" {
		log.Print("ot-payment-stripe: no core-webhook-url configured; the webhook_url sent with each checkout is used")
	}
	handler := paymentplugin.NewStripeHandler(paymentplugin.StripeConfig{
		SecretKey:         *secretKey,
		WebhookSecret:     *webhookSecret,
		CoreWebhookSecret: *coreSecret,
		CoreWebhookURL:    *coreURL,
		APIBase:           *apiBase,
	})
	srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("ot-payment-stripe listening on %s", *listen)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
