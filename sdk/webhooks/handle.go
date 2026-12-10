package webhooks

import (
	"context"
	"net/http"

	"github.com/rastrear2/selapay-sdk-go/api"
	"github.com/rastrear2/selapay-sdk-go/events"
)

// HandleResult é o resultado do Handle.
type HandleResult struct {
	Event api.Event
	// Handled é false quando o evento já tinha sido tratado (dedupe) ou o
	// tipo não tem tratador.
	Handled bool
}

// Handle confere (Verify), deduplica (se dedupe não for nil) e chama o
// tratador do tipo. Tipo sem tratador conclui sem erro. A falha do
// tratador sobe: responda 5xx e a plataforma entrega de novo.
func Handle(ctx context.Context, h *events.Handlers, body []byte, header http.Header, secret string,
	dedupe events.DedupeStore, opts ...VerifyOption) (HandleResult, error) {
	ev, err := Verify(body, header, secret, opts...)
	if err != nil {
		return HandleResult{}, err
	}
	m, err := events.MetaOf(ev)
	if err != nil {
		return HandleResult{}, &VerificationError{Code: CodeInvalidBody}
	}
	if dedupe != nil {
		seen, err := dedupe.Seen(ctx, m.ID)
		if err != nil {
			return HandleResult{}, err
		}
		if seen {
			return HandleResult{Event: ev}, nil
		}
	}
	handled, err := h.Dispatch(ctx, ev)
	if err != nil {
		return HandleResult{Event: ev}, err
	}
	if dedupe != nil {
		if err := dedupe.Mark(ctx, m.ID); err != nil {
			return HandleResult{Event: ev, Handled: handled}, err
		}
	}
	return HandleResult{Event: ev, Handled: handled}, nil
}
