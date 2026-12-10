package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/rastrear2/selapay-sdk-go/api"
)

// Poller é o que o agente usa do cliente: o pollEvents.
// *api.ClientWithResponses o satisfaz.
type Poller interface {
	PollEventsWithResponse(ctx context.Context, params *api.PollEventsParams, reqEditors ...api.RequestEditorFn) (*api.PollEventsResult, error)
}

// Failure descreve uma falha do tratador (sem o corpo do evento).
type Failure struct {
	EventID string
	Type    string
	Attempt int
}

// GapDecision é o que o OnGap decide quando o cursor venceu (410
// events_cursor_expired). ResumeFrom vazio para o agente com
// ErrCursorExpired.
type GapDecision struct {
	ResumeFrom api.PollEventsParamsFrom
}

// Timing são o relógio e a variação do recuo, trocáveis nos testes.
type Timing interface {
	// Sleep espera d ou até o ctx acabar.
	Sleep(ctx context.Context, d time.Duration)
	// Random devolve um número em [0, 1).
	Random() float64
}

type realTiming struct{}

func (realTiming) Sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (realTiming) Random() float64 { return rand.Float64() }

// Options configuram o agente.
type Options struct {
	// Cursor é onde a posição fica (obrigatório: sem ele, o reinício perde a posição).
	Cursor CursorStore
	// StartFrom só vale sem cursor salvo: Latest (padrão, com aviso no log) ou Earliest.
	StartFrom api.PollEventsParamsFrom
	// Types filtra os tipos; padrão: os tipos com tratador (todos, com OnAny ou sem tratador).
	Types []api.EventType
	// OnError é chamado a cada falha do tratador, antes de repetir.
	OnError func(err error, f Failure)
	// SkipAfter > 0: depois de SkipAfter falhas seguidas do mesmo evento,
	// chama OnDeadLetter e avança. Zero repete sem limite (D9).
	SkipAfter    int
	OnDeadLetter func(ctx context.Context, event api.Event, err error) error
	// OnGap decide de onde seguir quando o cursor venceu (410). Sem ele, ou
	// com ResumeFrom vazio, Run devolve ErrCursorExpired: reconcilie pelas
	// listas antes de decidir.
	OnGap func(ctx context.Context) (GapDecision, error)
	// Dedupe pula os eventos já tratados (o mesmo evento pelo webhook).
	Dedupe DedupeStore
	// Wait é a espera de cada leitura (zero: 25 s, o máximo do contrato).
	Wait time.Duration
	// Logger recebe só mensagem, id, tipo e código; nunca chave, segredo
	// nem corpo de evento. Padrão: slog.Default().
	Logger *slog.Logger
	// Timing troca o relógio (testes).
	Timing Timing
}

// ErrCursorExpired é o cursor de eventos já apagados (410
// events_cursor_expired) sem decisão do OnGap.
var ErrCursorExpired = errors.New("selapay: cursor de eventos vencido (events_cursor_expired)")

// FatalError é uma resposta que o agente não sabe tratar (credencial,
// permissão, pedido): ele para.
type FatalError struct {
	Status int
	Code   string
}

func (e *FatalError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("selapay: pollEvents respondeu %d", e.Status)
	}
	return fmt.Sprintf("selapay: pollEvents respondeu %d %s", e.Status, e.Code)
}

// MaxWait é a espera máxima do pollEvents.
const MaxWait = 25 * time.Second

const (
	handlerBase = time.Second
	handlerMax  = 5 * time.Minute
	networkBase = time.Second
	networkMax  = time.Minute
	// pageLimit é o limite de cada leitura.
	pageLimit = 100
	// maxFilterTypes é o máximo de tipos no filtro do contrato.
	maxFilterTypes = 32
)

// Backoff é o recuo: base dobrando até o teto, vezes uma variação entre
// 0,5 e 1.
func Backoff(attempt int, base, maxDelay time.Duration, random float64) time.Duration {
	d := float64(base) * math.Pow(2, float64(max(0, attempt-1)))
	d = min(d, float64(maxDelay))
	return time.Duration(math.Round(d * (0.5 + random/2)))
}

// Agent lê o pollEvents com espera longa e entrega aos tratadores.
type Agent struct {
	client   Poller
	handlers *Handlers
	o        Options
	log      *slog.Logger
	timing   Timing
}

// NewAgent monta o agente.
func NewAgent(client Poller, handlers *Handlers, o Options) (*Agent, error) {
	if client == nil || handlers == nil {
		return nil, errors.New("selapay: o agente precisa do cliente e dos tratadores")
	}
	if o.Cursor == nil {
		return nil, errors.New("selapay: o agente precisa de um CursorStore")
	}
	switch o.StartFrom {
	case "":
		o.StartFrom = api.Latest
	case api.Latest, api.Earliest:
	default:
		return nil, fmt.Errorf("selapay: StartFrom inválido: %q", o.StartFrom)
	}
	if o.Wait <= 0 || o.Wait > MaxWait {
		o.Wait = MaxWait
	}
	a := &Agent{client: client, handlers: handlers, o: o, log: o.Logger, timing: o.Timing}
	if a.log == nil {
		a.log = slog.Default()
	}
	if a.timing == nil {
		a.timing = realTiming{}
	}
	return a, nil
}

// Run lê, entrega um evento por vez na ordem e salva o cursor só depois de
// a página inteira terminar sem erro (pelo menos uma vez: depois de uma
// queda, a página volta inteira; deduplique pelo id). Devolve nil quando
// o ctx acaba, sem perder o cursor; ErrCursorExpired, *FatalError ou o
// erro do CursorStore param o agente.
func (a *Agent) Run(ctx context.Context) error {
	if l, ok := a.o.Cursor.(Locker); ok {
		unlock, err := l.Lock(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = unlock(context.WithoutCancel(ctx)) }()
	} else {
		a.log.WarnContext(ctx, "sela: o cursor não tem trava; rode uma instância só do agente por cursor")
	}
	return a.loop(ctx)
}

func (a *Agent) types() []api.EventType {
	if a.o.Types != nil {
		return a.o.Types
	}
	if a.handlers.HasAny() {
		return nil
	}
	if t := a.handlers.Types(); len(t) <= maxFilterTypes {
		return t
	}
	return nil
}

type problemBody struct {
	Code string `json:"code"`
}

func codeOf(body []byte) string {
	var p problemBody
	if json.Unmarshal(body, &p) != nil {
		return ""
	}
	return p.Code
}

func (a *Agent) loop(ctx context.Context) error {
	cursor, err := a.o.Cursor.Load(ctx)
	if err != nil {
		return fmt.Errorf("selapay: ler o cursor: %w", err)
	}
	startFrom := a.o.StartFrom
	if cursor == "" && startFrom == api.Latest {
		a.log.WarnContext(ctx, "sela: sem cursor salvo; começando dos eventos novos (StartFrom: latest)")
	}
	types := a.types()
	wait := int(a.o.Wait / time.Second)
	limit := pageLimit
	networkFailures := 0

	for ctx.Err() == nil {
		params := &api.PollEventsParams{Wait: &wait, Limit: &limit}
		if cursor != "" {
			c := cursor
			params.After = &c
		} else {
			f := startFrom
			params.From = &f
		}
		if len(types) > 0 {
			t := types
			params.Type = &t
		}
		res, err := a.client.PollEventsWithResponse(ctx, params)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			networkFailures++
			a.log.WarnContext(ctx, "sela: falha de rede ao ler eventos; nova tentativa com recuo",
				slog.Int("attempt", networkFailures))
			a.timing.Sleep(ctx, Backoff(networkFailures, networkBase, networkMax, a.timing.Random()))
			continue
		}
		status := res.StatusCode()
		if res.JSON200 == nil {
			code := codeOf(res.Body)
			switch {
			case status == http.StatusTooManyRequests:
				after, convErr := strconv.Atoi(res.HTTPResponse.Header.Get("Retry-After"))
				if convErr != nil || after <= 0 {
					after = 5
				}
				a.log.WarnContext(ctx, "sela: limite de leituras; aguardando o Retry-After", slog.String("code", code))
				a.timing.Sleep(ctx, time.Duration(after)*time.Second+time.Duration(a.timing.Random()*float64(time.Second)))
				continue
			case status == http.StatusGone:
				a.log.ErrorContext(ctx, "sela: o cursor é de eventos já apagados", slog.String("code", code))
				var d GapDecision
				if a.o.OnGap != nil {
					if d, err = a.o.OnGap(ctx); err != nil {
						return err
					}
				}
				if d.ResumeFrom != api.Latest && d.ResumeFrom != api.Earliest {
					return ErrCursorExpired
				}
				cursor, startFrom = "", d.ResumeFrom
				continue
			case status >= 500:
				networkFailures++
				a.log.WarnContext(ctx, "sela: a API falhou ao ler eventos; nova tentativa com recuo",
					slog.Int("status", status), slog.String("code", code))
				a.timing.Sleep(ctx, Backoff(networkFailures, networkBase, networkMax, a.timing.Random()))
				continue
			}
			return &FatalError{Status: status, Code: code}
		}
		networkFailures = 0
		page := res.JSON200
		for _, ev := range page.Data {
			if !a.deliver(ctx, ev) {
				return nil // parou no meio: o cursor fica o da página anterior
			}
		}
		if next := page.Meta.NextCursor; next != cursor {
			if err := a.o.Cursor.Save(ctx, next); err != nil {
				return fmt.Errorf("selapay: gravar o cursor: %w", err)
			}
			cursor = next
		}
	}
	return nil
}

// deliver entrega um evento, repetindo com recuo; false se o agente parou.
func (a *Agent) deliver(ctx context.Context, ev api.Event) bool {
	m, err := MetaOf(ev)
	if err != nil {
		// Corpo fora do contrato não tem como ser tratado: segue sem travar a fila.
		a.log.ErrorContext(ctx, "sela: evento sem id ou tipo; pulado")
		return true
	}
	if a.o.Dedupe != nil {
		if seen, err := a.o.Dedupe.Seen(ctx, m.ID); err == nil && seen {
			return true
		}
	}
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return false
		}
		_, err := a.handlers.Dispatch(ctx, ev)
		if err == nil {
			if a.o.Dedupe != nil {
				if err := a.o.Dedupe.Mark(ctx, m.ID); err != nil {
					a.log.WarnContext(ctx, "sela: não foi possível marcar o evento no dedupe", slog.String("eventId", m.ID))
				}
			}
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if a.o.OnError != nil {
			a.o.OnError(err, Failure{EventID: m.ID, Type: m.Type, Attempt: attempt})
		}
		a.log.WarnContext(ctx, "sela: o tratador falhou; o evento será repetido",
			slog.String("eventId", m.ID), slog.String("type", m.Type), slog.Int("attempt", attempt))
		if a.o.SkipAfter > 0 && attempt >= a.o.SkipAfter {
			a.log.ErrorContext(ctx, "sela: evento pulado depois de falhas seguidas",
				slog.String("eventId", m.ID), slog.String("type", m.Type))
			if a.o.OnDeadLetter != nil {
				if derr := a.o.OnDeadLetter(ctx, ev, err); derr != nil {
					a.log.WarnContext(ctx, "sela: o OnDeadLetter falhou", slog.String("eventId", m.ID))
				}
			}
			return true
		}
		a.timing.Sleep(ctx, Backoff(attempt, handlerBase, handlerMax, a.timing.Random()))
	}
}
