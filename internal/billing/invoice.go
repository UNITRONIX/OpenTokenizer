package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/UNITRONIX/OpenTokenizer/internal/store"
)

// BuildInvoice creates an invoice for [start, end) from recorded usage and
// top-ups. Re-generating an invoice for the same period returns
// store.ErrInvoiceExists.
func (e *Engine) BuildInvoice(ctx context.Context, accountID int64, start, end time.Time) (store.Invoice, error) {
	if !end.After(start) {
		return store.Invoice{}, errors.New("invoice period end must be after start")
	}
	if _, err := e.store.GetAccount(ctx, accountID); err != nil {
		return store.Invoice{}, err
	}
	rows, err := e.store.UsageReport(ctx, store.UsageFilter{AccountID: accountID, Since: start, Until: end})
	if err != nil {
		return store.Invoice{}, err
	}
	lines := make([]store.InvoiceLine, 0, len(rows)+1)
	var total int64
	for _, r := range rows {
		tokens := r.PromptTokens + r.CompletionTokens + r.ThinkingTokens
		lines = append(lines, store.InvoiceLine{
			Description:  fmt.Sprintf("Usage: %s", r.ModelID),
			ModelID:      r.ModelID,
			Quantity:     tokens,
			Unit:         "tokens",
			AmountMicros: r.CostMicros,
		})
		total += r.CostMicros
	}
	if topups, err := e.store.PeriodTopupMicros(ctx, accountID, start, end); err != nil {
		return store.Invoice{}, err
	} else if topups > 0 {
		lines = append(lines, store.InvoiceLine{
			Description:  "Credit top-ups",
			Unit:         "credits",
			AmountMicros: topups,
		})
	}
	inv := store.Invoice{
		AccountID:   accountID,
		PeriodStart: start.UTC(),
		PeriodEnd:   end.UTC(),
		TotalMicros: total,
		Lines:       lines,
		Status:      "issued",
	}
	return e.store.CreateInvoice(ctx, inv)
}
