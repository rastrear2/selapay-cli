// Package events recebe os eventos da plataforma sem URL pública (spec
// 033): os tratadores por tipo (Handlers), o agente que lê o pollEvents
// com espera longa (Agent) e onde guardar o cursor (CursorStore). Os
// mesmos tratadores servem ao webhook (pacote webhooks). É cola de
// transporte: laço, cursor e recuo, sem regra de negócio.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/rastrear2/selapay-sdk-go/api"
)

// Handler trata um evento de um grupo. Devolver erro faz o agente repetir
// o evento (e o webhook responder falha, para a plataforma entregar de novo).
type Handler[T any] func(ctx context.Context, event T) error

// Handlers são os tratadores por tipo de evento: um por tipo, com o
// objeto do grupo tipado pelo contrato (OnCharge recebe a api.EventCharge,
// cujo Data.Object é a Charge).
//
// Registrar um tipo fora do grupo, ou o mesmo tipo duas vezes, é erro de
// programação e entra em pânico na hora do registro, como o
// http.ServeMux.
type Handlers struct {
	mu     sync.RWMutex
	byType map[string]func(context.Context, api.Event) error
	any    func(context.Context, api.Event) error
}

// NewHandlers cria o registro vazio.
func NewHandlers() *Handlers {
	return &Handlers{byType: map[string]func(context.Context, api.Event) error{}}
}

func register[T any](h *Handlers, t string, valid bool, as func(api.Event) (T, error), fn Handler[T]) *Handlers {
	if !valid {
		panic(fmt.Sprintf("selapay: %q não é um tipo deste grupo de eventos", t))
	}
	if fn == nil {
		panic("selapay: tratador nil para " + t)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, dup := h.byType[t]; dup {
		panic("selapay: já existe tratador para " + t)
	}
	h.byType[t] = func(ctx context.Context, e api.Event) error {
		v, err := as(e)
		if err != nil {
			return fmt.Errorf("selapay: corpo do evento %s fora do contrato: %w", t, err)
		}
		return fn(ctx, v)
	}
	return h
}

// OnCharge registra o tratador de um evento da cobrança (charge.*).
func (h *Handlers) OnCharge(t api.EventTypeCharge, fn Handler[api.EventCharge]) *Handlers {
	return register(h, string(t), t.Valid(), api.Event.AsEventCharge, fn)
}

// OnSubscription registra o tratador de um evento da assinatura (subscription.*).
func (h *Handlers) OnSubscription(t api.EventTypeSubscription, fn Handler[api.EventSubscription]) *Handlers {
	return register(h, string(t), t.Valid(), api.Event.AsEventSubscription, fn)
}

// OnSubaccount registra o tratador de um evento da subconta (subaccount.*).
func (h *Handlers) OnSubaccount(t api.EventTypeSubaccount, fn Handler[api.EventSubaccount]) *Handlers {
	return register(h, string(t), t.Valid(), api.Event.AsEventSubaccount, fn)
}

// OnPayout registra o tratador de um evento do saque (payout.*).
func (h *Handlers) OnPayout(t api.EventTypePayout, fn Handler[api.EventPayout]) *Handlers {
	return register(h, string(t), t.Valid(), api.Event.AsEventPayout, fn)
}

// OnCustomerPortal registra o tratador de um evento da área do cliente (customer_portal.*).
func (h *Handlers) OnCustomerPortal(t api.EventTypeCustomerPortal, fn Handler[api.EventCustomerPortal]) *Handlers {
	return register(h, string(t), t.Valid(), api.Event.AsEventCustomerPortal, fn)
}

// OnCardRequest registra o tratador de um evento do pedido do cartão (card_request.*).
func (h *Handlers) OnCardRequest(t api.EventTypeCardRequest, fn Handler[api.EventCardRequest]) *Handlers {
	return register(h, string(t), t.Valid(), api.Event.AsEventCardRequest, fn)
}

// OnAny registra o tratador dos tipos sem tratador próprio (o evento cru,
// com o corpo exatamente como a plataforma o gravou). Com ele, o agente lê
// todos os tipos.
func (h *Handlers) OnAny(fn Handler[api.Event]) *Handlers {
	if fn == nil {
		panic("selapay: tratador nil em OnAny")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.any != nil {
		panic("selapay: OnAny já foi registrado")
	}
	h.any = fn
	return h
}

// Types são os tipos com tratador próprio, em ordem.
func (h *Handlers) Types() []api.EventType {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]api.EventType, 0, len(h.byType))
	for t := range h.byType {
		out = append(out, api.EventType(t))
	}
	slices.Sort(out)
	return out
}

// HasAny diz se há o tratador de todos os tipos (OnAny).
func (h *Handlers) HasAny() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.any != nil
}

// Meta é o id e o tipo de um evento, sem o resto do corpo.
type Meta struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

// ErrInvalidEvent é o corpo sem id ou sem tipo.
var ErrInvalidEvent = errors.New("selapay: evento sem id ou sem tipo")

// MetaOf lê o id e o tipo do evento.
func MetaOf(e api.Event) (Meta, error) {
	raw, err := e.MarshalJSON()
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return Meta{}, fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	if m.ID == "" || m.Type == "" {
		return Meta{}, ErrInvalidEvent
	}
	return m, nil
}

// Dispatch entrega o evento ao tratador do tipo (ou ao OnAny). Devolve
// false sem erro quando não há tratador: o evento conta como tratado.
func (h *Handlers) Dispatch(ctx context.Context, e api.Event) (bool, error) {
	m, err := MetaOf(e)
	if err != nil {
		return false, err
	}
	h.mu.RLock()
	fn, ok := h.byType[m.Type]
	anyFn := h.any
	h.mu.RUnlock()
	switch {
	case ok:
		return true, fn(ctx, e)
	case anyFn != nil:
		return true, anyFn(ctx, e)
	}
	return false, nil
}
