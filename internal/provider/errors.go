package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Error is a failure that maps directly onto an OpenAI-style API error
// response for the integrator.
type Error struct {
	Status  int
	Type    string
	Code    string
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

func ModelNotFound(providerName, model, detail string) *Error {
	msg := fmt.Sprintf("upstream model %q was not found on provider %q", model, providerName)
	if detail != "" {
		msg += ": " + detail
	}
	return &Error{
		Status:  http.StatusNotFound,
		Type:    "invalid_request_error",
		Code:    "model_not_found",
		Message: msg,
	}
}

func Unavailable(providerName string, err error) *Error {
	return &Error{
		Status:  http.StatusServiceUnavailable,
		Type:    "server_error",
		Code:    "provider_unavailable",
		Message: fmt.Sprintf("provider %q is unavailable: %v", providerName, err),
	}
}

func Timeout(providerName string) *Error {
	return &Error{
		Status:  http.StatusGatewayTimeout,
		Type:    "server_error",
		Code:    "upstream_timeout",
		Message: fmt.Sprintf("provider %q did not respond in time", providerName),
	}
}

func UpstreamStatus(providerName string, status int, detail string) *Error {
	switch {
	case status == http.StatusNotFound:
		return &Error{
			Status:  http.StatusNotFound,
			Type:    "invalid_request_error",
			Code:    "model_not_found",
			Message: fmt.Sprintf("provider %q reported that the model was not found: %s", providerName, detail),
		}
	case status == http.StatusTooManyRequests:
		return &Error{
			Status:  http.StatusTooManyRequests,
			Type:    "rate_limit_error",
			Code:    "rate_limited",
			Message: fmt.Sprintf("provider %q is rate limiting requests: %s", providerName, detail),
		}
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return &Error{
			Status:  http.StatusBadRequest,
			Type:    "invalid_request_error",
			Code:    "upstream_bad_request",
			Message: fmt.Sprintf("provider %q rejected the request: %s", providerName, detail),
		}
	default:
		return &Error{
			Status:  http.StatusBadGateway,
			Type:    "server_error",
			Code:    "upstream_error",
			Message: fmt.Sprintf("provider %q returned HTTP %d: %s", providerName, status, detail),
		}
	}
}

// transportError converts an error from http.Client.Do into a provider error.
// Client cancellations are passed through so the API layer can detect them.
func transportError(providerName string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Timeout(providerName)
	}
	return Unavailable(providerName, err)
}

// streamError converts an error raised while reading the upstream stream.
func streamError(providerName string, ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return Timeout(providerName)
		}
		return ctxErr
	}
	return &Error{
		Status:  http.StatusBadGateway,
		Type:    "server_error",
		Code:    "upstream_error",
		Message: fmt.Sprintf("provider %q sent an invalid response: %v", providerName, err),
	}
}

func readErrorBody(resp *http.Response) string {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return parseErrorMessage(body)
}

// parseErrorMessage extracts a human readable message from an upstream error
// body shaped like {"error": "..."} (Ollama) or
// {"error": {"message": "..."}} (OpenAI-compatible).
func parseErrorMessage(body []byte) string {
	var nested struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(body, &nested); err == nil && len(nested.Error) > 0 {
		var s string
		if err := json.Unmarshal(nested.Error, &s); err == nil && s != "" {
			return s
		}
		var obj struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(nested.Error, &obj); err == nil && obj.Message != "" {
			return obj.Message
		}
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 500 {
		msg = msg[:500] + "..."
	}
	if msg == "" {
		msg = "empty response body"
	}
	return msg
}
