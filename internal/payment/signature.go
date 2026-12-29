package payment

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SignatureHeader carries the normalized webhook signature from a payment
// plugin to the core and between payment providers and plugins are verified by
// the plugins themselves.
const SignatureHeader = "X-OpenTokenizer-Signature"

// DefaultSignatureTolerance is the maximum accepted clock skew / replay window
// for signed webhook deliveries.
const DefaultSignatureTolerance = 5 * time.Minute

var ErrInvalidSignature = errors.New("invalid webhook signature")

// Sign computes the hex HMAC-SHA256 of "<unix>.<body>" with secret.
func Sign(secret string, timestamp time.Time, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp.Unix(), 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// SignatureHeaderValue builds the header value "t=<unix>,v1=<hex>".
func SignatureHeaderValue(secret string, timestamp time.Time, body []byte) string {
	return fmt.Sprintf("t=%d,v1=%s", timestamp.Unix(), Sign(secret, timestamp, body))
}

// VerifySignature checks the "t=<unix>,v1=<hex>" header against the body and
// enforces the replay tolerance window. Missing or malformed headers and
// mismatching signatures both return ErrInvalidSignature.
func VerifySignature(secret, header string, body []byte, now time.Time, tolerance time.Duration) error {
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("%w: webhook secret is not configured", ErrInvalidSignature)
	}
	if tolerance <= 0 {
		tolerance = DefaultSignatureTolerance
	}
	var (
		tsRaw  string
		sigs   []string
		hasTS  bool
		hasSig bool
	)
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "t":
			tsRaw = strings.TrimSpace(value)
			hasTS = true
		case "v1":
			sigs = append(sigs, strings.TrimSpace(value))
			hasSig = true
		}
	}
	if !hasTS || !hasSig {
		return fmt.Errorf("%w: malformed signature header", ErrInvalidSignature)
	}
	tsUnix, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: invalid timestamp", ErrInvalidSignature)
	}
	ts := time.Unix(tsUnix, 0)
	diff := now.Sub(ts)
	if diff < 0 {
		diff = -diff
	}
	if diff > tolerance {
		return fmt.Errorf("%w: timestamp outside the allowed window", ErrInvalidSignature)
	}
	expected := Sign(secret, ts, body)
	for _, sig := range sigs {
		if hmac.Equal([]byte(expected), []byte(sig)) {
			return nil
		}
	}
	return fmt.Errorf("%w: signature mismatch", ErrInvalidSignature)
}
