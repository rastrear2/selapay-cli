package events_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	selapay "github.com/rastrear2/selapay-sdk-go"
	"github.com/rastrear2/selapay-sdk-go/api"
	"github.com/rastrear2/selapay-sdk-go/events"
	"github.com/rastrear2/selapay-sdk-go/internal/fake"
)

const apiKey = "sk_test_chave_que_nao_pode_ir_ao_log"

type harness struct {
	feed   *fake.Feed
	client *api.ClientWithResponses
	timing *fake.Timing
	log    *fake.Log
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	f := &fake.Feed{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := selapay.NewClient(srv.URL, apiKey)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{feed: f, client: c, timing: &fake.Timing{}, log: &fake.Log{}}
}

func seqOf(t *testing.T, e api.EventCharge) int {
	t.Helper()
	return int(e.Data.Object.AmountCents / 100)
}

func hangUp(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// TestAgent cobre o critério 12 (e o 14, no registro): ordem, cursor
// depois da página, recuo sem pular, SkipAfter, retomada, Retry-After,
// rede e 5xx, 410 e o cancelamento sem perder o cursor.
func TestAgent(t *testing.T) {
	type tc struct {
		name      string
		events    int
		purged    int
		cursor    string
		startFrom api.PollEventsParamsFrom
		script    []func(http.ResponseWriter)
		// failing: seq → quantas vezes falha (-1: sempre).
		failing   map[int]int
		cancelAt  int // seq que cancela o ctx ao ser tratado
		skipAfter int
		onGap     *api.PollEventsParamsFrom
		wantOrder []int
		wantSaved string
		wantSleep []time.Duration
		wantErr   error
		wantFails []int
		wantDead  int
		check     func(t *testing.T, h *harness)
	}
	earliest := api.Earliest
	cases := []tc{
		{
			name: "entrega na ordem e salva o cursor só depois da página", events: 5, startFrom: api.Earliest,
			wantOrder: []int{1, 2, 3, 4, 5}, wantSaved: fake.Cursor(5),
			check: func(t *testing.T, h *harness) {
				q := h.feed.Requests[0]
				if q.Get("wait") != "25" || q.Get("from") != "earliest" || !slices.Equal(q["type"], []string{"charge.received"}) {
					t.Errorf("primeira leitura: %v", q)
				}
				if h.feed.Auth[0] != "Bearer "+apiKey || !strings.HasPrefix(h.feed.UserAgents[0], "selapay-sdk-go/") {
					t.Errorf("cabeçalhos: %q %q", h.feed.Auth[0], h.feed.UserAgents[0])
				}
				if !strings.Contains(h.log.Text(), "instância só") {
					t.Error("sem trava, o agente avisa")
				}
			},
		},
		{
			name: "repete o evento que falhou com recuo, sem pular", events: 2, startFrom: api.Earliest,
			failing: map[int]int{1: 3}, wantOrder: []int{1, 2}, wantSaved: fake.Cursor(2),
			wantSleep: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}, wantFails: []int{1, 2, 3},
		},
		{
			name: "SkipAfter chama o OnDeadLetter e avança", events: 3, startFrom: api.Earliest,
			failing: map[int]int{2: -1}, skipAfter: 2, wantOrder: []int{1, 3}, wantSaved: fake.Cursor(3), wantDead: 1,
			wantFails: []int{1, 2},
		},
		{
			name: "retoma do cursor salvo", events: 4, cursor: fake.Cursor(2),
			wantOrder: []int{3, 4}, wantSaved: fake.Cursor(4),
		},
		{
			name: "sem cursor salvo, começa do latest e avisa", events: 4,
			wantOrder: nil, wantSaved: fake.Cursor(4),
			check: func(t *testing.T, h *harness) {
				if h.feed.Requests[0].Get("from") != "latest" || !strings.Contains(h.log.Text(), "StartFrom: latest") {
					t.Errorf("latest: %v", h.feed.Requests[0])
				}
			},
		},
		{
			name: "respeita o Retry-After e reconecta na rede e no 5xx", events: 1, startFrom: api.Earliest,
			script: []func(http.ResponseWriter){
				func(w http.ResponseWriter) {
					w.Header().Set("Retry-After", "7")
					fake.Problem(w, 429, "too_many_waiting_requests", nil)
				},
				// A conexão reaproveitada que cai é repetida uma vez pelo
				// próprio net/http; a segunda queda chega ao agente.
				hangUp, hangUp,
				func(w http.ResponseWriter) { fake.Problem(w, 503, "unavailable", nil) },
			},
			wantOrder: []int{1}, wantSaved: fake.Cursor(1),
			wantSleep: []time.Duration{8 * time.Second, time.Second, 2 * time.Second},
		},
		{
			name: "410 sem decisão para com ErrCursorExpired", events: 3, purged: 2, cursor: fake.Cursor(1),
			wantErr: events.ErrCursorExpired, wantSaved: fake.Cursor(1),
		},
		{
			name: "410 com OnGap segue do earliest", events: 3, purged: 2, cursor: fake.Cursor(1), onGap: &earliest,
			wantOrder: []int{3}, wantSaved: fake.Cursor(3),
		},
		{
			name: "o cancelamento no meio da página não perde o cursor", events: 3, cursor: fake.Cursor(0),
			cancelAt: 2, wantOrder: []int{1, 2}, wantSaved: fake.Cursor(0),
			check: func(t *testing.T, h *harness) {
				if txt := h.log.Text(); strings.Contains(txt, "amountCents") || strings.Contains(txt, apiKey) {
					t.Errorf("corpo ou chave no log: %s", txt)
				}
			},
		},
		{
			name: "401 para o agente", script: []func(http.ResponseWriter){
				func(w http.ResponseWriter) { fake.Problem(w, 401, "unauthorized", nil) },
			},
			wantErr: &events.FatalError{}, wantSaved: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.feed.Add(c.events, "charge.received")
			h.feed.PurgedThrough = c.purged
			h.feed.Script = c.script
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h.feed.OnEmpty = cancel
			store := events.NewMemoryCursor(c.cursor)
			var order []int
			fails := map[int]int{}
			for k, v := range c.failing {
				fails[k] = v
			}
			hs := events.NewHandlers().OnCharge(api.EventTypeChargeChargeReceived, func(_ context.Context, e api.EventCharge) error {
				n := seqOf(t, e)
				if store.Current() != c.cursor {
					t.Errorf("o cursor foi salvo antes do fim da página")
				}
				if left := fails[n]; left != 0 {
					fails[n] = left - 1
					return errors.New("banco do cliente fora")
				}
				order = append(order, n)
				if n == c.cancelAt {
					cancel()
				}
				return nil
			})
			var attempts []int
			dead := 0
			o := events.Options{Cursor: store, StartFrom: c.startFrom, Logger: h.log.Logger(), Timing: h.timing,
				SkipAfter: c.skipAfter,
				OnError:   func(_ error, f events.Failure) { attempts = append(attempts, f.Attempt) },
				OnDeadLetter: func(context.Context, api.Event, error) error {
					dead++
					return nil
				}}
			if c.onGap != nil {
				o.OnGap = func(context.Context) (events.GapDecision, error) {
					return events.GapDecision{ResumeFrom: *c.onGap}, nil
				}
			}
			a, err := events.NewAgent(h.client, hs, o)
			if err != nil {
				t.Fatal(err)
			}
			err = a.Run(ctx)
			var fatal *events.FatalError
			switch {
			case c.wantErr == nil && err != nil:
				t.Fatalf("Run: %v", err)
			case errors.As(c.wantErr, &fatal):
				if !errors.As(err, &fatal) || fatal.Status != 401 {
					t.Fatalf("Run = %v; quer FatalError 401", err)
				}
			case c.wantErr != nil && !errors.Is(err, c.wantErr):
				t.Fatalf("Run = %v; quer %v", err, c.wantErr)
			}
			if !slices.Equal(order, c.wantOrder) {
				t.Errorf("ordem = %v; quer %v", order, c.wantOrder)
			}
			if got := store.Current(); got != c.wantSaved {
				t.Errorf("cursor = %q; quer %q", got, c.wantSaved)
			}
			if c.wantSleep != nil && !slices.Equal(h.timing.Sleeps(), c.wantSleep) {
				t.Errorf("esperas = %v; quer %v", h.timing.Sleeps(), c.wantSleep)
			}
			if !slices.Equal(attempts, c.wantFails) {
				t.Errorf("OnError = %v; quer %v", attempts, c.wantFails)
			}
			if dead != c.wantDead {
				t.Errorf("OnDeadLetter = %d; quer %d", dead, c.wantDead)
			}
			if strings.Contains(h.log.Text(), apiKey) {
				t.Error("a chave foi ao log")
			}
			if c.check != nil {
				c.check(t, h)
			}
		})
	}
}

func TestAgent_DedupeSkipsSeenEvents(t *testing.T) {
	h := newHarness(t)
	h.feed.Add(3, "charge.received")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.feed.OnEmpty = cancel
	d := events.NewMemoryDedupe(0)
	_ = d.Mark(ctx, string(fakeID(2)))
	var order []int
	hs := events.NewHandlers().OnCharge(api.EventTypeChargeChargeReceived, func(_ context.Context, e api.EventCharge) error {
		order = append(order, seqOf(t, e))
		return nil
	})
	a, _ := events.NewAgent(h.client, hs, events.Options{Cursor: events.NewMemoryCursor(""), StartFrom: api.Earliest, Dedupe: d,
		Logger: h.log.Logger(), Timing: h.timing})
	if err := a.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []int{1, 3}) {
		t.Fatalf("ordem = %v", order)
	}
}

func fakeID(seq int) []byte {
	return []byte("0198b2c4-1d2e-7f00-8000-" + strings.Repeat("0", 11) + string(rune('0'+seq)))
}

func TestAgent_OnAnyReadsAllTypes(t *testing.T) {
	h := newHarness(t)
	h.feed.Add(1, "payout.done")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.feed.OnEmpty = cancel
	got := 0
	hs := events.NewHandlers().OnAny(func(context.Context, api.Event) error {
		got++
		return nil
	})
	a, _ := events.NewAgent(h.client, hs, events.Options{Cursor: events.NewMemoryCursor(""), StartFrom: api.Earliest,
		Logger: h.log.Logger(), Timing: h.timing})
	if err := a.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got != 1 || h.feed.Requests[0].Has("type") {
		t.Fatalf("OnAny: %d tratados, filtro %v", got, h.feed.Requests[0]["type"])
	}
}

func TestHandlers_Registration(t *testing.T) {
	cases := []struct {
		name string
		do   func(h *events.Handlers)
	}{
		{"tipo repetido", func(h *events.Handlers) {
			h.OnCharge(api.EventTypeChargeChargeReceived, func(context.Context, api.EventCharge) error { return nil })
			h.OnCharge(api.EventTypeChargeChargeReceived, func(context.Context, api.EventCharge) error { return nil })
		}},
		{"tipo de outro grupo", func(h *events.Handlers) {
			h.OnSubscription("charge.received", func(context.Context, api.EventSubscription) error { return nil })
		}},
		{"tratador nil", func(h *events.Handlers) { h.OnPayout(api.EventTypePayoutPayoutDone, nil) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("o registro devia recusar")
				}
			}()
			c.do(events.NewHandlers())
		})
	}
	h := events.NewHandlers().
		OnSubscription(api.EventTypeSubscriptionSubscriptionPastDue, func(context.Context, api.EventSubscription) error { return nil }).
		OnCharge(api.EventTypeChargeChargeReceived, func(context.Context, api.EventCharge) error { return nil })
	if got := h.Types(); !slices.Equal(got, []api.EventType{"charge.received", "subscription.past_due"}) {
		t.Fatalf("Types = %v", got)
	}
}

func TestFileCursor_AtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor")
	c := events.NewFileCursor(p)
	ctx := context.Background()
	if v, err := c.Load(ctx); err != nil || v != "" {
		t.Fatalf("primeira vez: %q %v", v, err)
	}
	for _, want := range []string{fake.Cursor(1), fake.Cursor(2)} {
		if err := c.Save(ctx, want); err != nil {
			t.Fatal(err)
		}
		if v, _ := c.Load(ctx); v != want {
			t.Fatalf("Load = %q; quer %q", v, want)
		}
	}
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("permissão = %v %v", st.Mode().Perm(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) != 0 {
		t.Fatalf("temporário sobrou: %v", left)
	}
}

func TestBackoff(t *testing.T) {
	cases := []struct {
		attempt int
		random  float64
		want    time.Duration
	}{
		{1, 1, time.Second}, {2, 1, 2 * time.Second}, {10, 1, 5 * time.Minute}, {1, 0, 500 * time.Millisecond},
	}
	for _, c := range cases {
		if got := events.Backoff(c.attempt, time.Second, 5*time.Minute, c.random); got != c.want {
			t.Errorf("Backoff(%d, %v) = %v; quer %v", c.attempt, c.random, got, c.want)
		}
	}
}
