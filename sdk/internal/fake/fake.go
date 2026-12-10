// Package fake é o servidor falso dos testes do SDK: responde como o
// contrato (pollEvents, getMe e os endpoints de webhook), em memória.
package fake

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Cursor é o cursor opaco do número (o mesmo formato do servidor).
func Cursor(seq int) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(seq))
	return "c1." + base64.RawURLEncoding.EncodeToString(b[:])
}

// SeqOf lê o número do cursor.
func SeqOf(c string) int {
	b, _ := base64.RawURLEncoding.DecodeString(c[3:])
	return int(binary.BigEndian.Uint64(b))
}

// Event é o corpo de um evento de cobrança, no formato do contrato.
func Event(seq int, typ string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"id":            fmt.Sprintf("0198b2c4-1d2e-7f00-8000-%012d", seq),
		"type":          typ,
		"createdAt":     "2026-12-09T10:00:00Z",
		"environment":   "test",
		"tenantId":      "0198b2c4-1d2e-7f00-8000-0000000000aa",
		"applicationId": nil,
		"data": map[string]any{"objectType": "charge", "object": map[string]any{
			"id": fmt.Sprintf("0198b2c4-1d2e-7f00-8000-%012d", 1000+seq), "amountCents": seq * 100, "paymentUrl": "https://pagar.exemplo/x",
		}},
	})
	return b
}

// JSON escreve a resposta.
func JSON(w http.ResponseWriter, status int, body any) {
	ct := "application/json"
	if status >= 400 {
		ct = "application/problem+json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Problem escreve o problem+json do contrato.
func Problem(w http.ResponseWriter, status int, code string, extra map[string]any) {
	p := map[string]any{"type": "about:blank", "title": "x", "status": status, "requestId": "req", "code": code}
	for k, v := range extra {
		p[k] = v
	}
	JSON(w, status, p)
}

// Feed é o feed de eventos com o protocolo do pollEvents.
type Feed struct {
	mu            sync.Mutex
	events        []json.RawMessage
	types         []string
	PurgedThrough int
	Requests      []url.Values
	Auth          []string
	UserAgents    []string
	// Script são respostas forçadas, na ordem (antes de ler o feed).
	Script []func(w http.ResponseWriter)
	// OnEmpty roda quando uma leitura volta vazia.
	OnEmpty func()
}

// Add grava n eventos do tipo.
func (f *Feed) Add(n int, typ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for range n {
		f.events = append(f.events, Event(len(f.events)+1, typ))
		f.types = append(f.types, typ)
	}
}

// ServeHTTP implementa o pollEvents.
func (f *Feed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	q := r.URL.Query()
	f.Requests = append(f.Requests, q)
	f.Auth = append(f.Auth, r.Header.Get("Authorization"))
	f.UserAgents = append(f.UserAgents, r.Header.Get("User-Agent"))
	if len(f.Script) > 0 {
		forced := f.Script[0]
		f.Script = f.Script[1:]
		f.mu.Unlock()
		forced(w)
		return
	}
	if r.URL.Path != "/v1/events/feed" {
		f.mu.Unlock()
		Problem(w, 404, "not_found", nil)
		return
	}
	head := len(f.events)
	var start int
	switch {
	case q.Has("after"):
		start = SeqOf(q.Get("after"))
		if start < f.PurgedThrough {
			f.mu.Unlock()
			Problem(w, 410, "events_cursor_expired", nil)
			return
		}
	case q.Get("from") == "latest":
		f.mu.Unlock()
		JSON(w, 200, map[string]any{"data": []any{}, "meta": map[string]any{"requestId": "r", "nextCursor": Cursor(head), "hasMore": false}})
		return
	default:
		start = f.PurgedThrough
	}
	limit := 100
	if v := q.Get("limit"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	types := q["type"]
	var page []json.RawMessage
	next, hasMore := head, false
	for i := start; i < head; i++ {
		if len(types) > 0 && !slices.Contains(types, f.types[i]) {
			continue
		}
		if len(page) == limit {
			hasMore = true
			next = i
			break
		}
		page = append(page, f.events[i])
	}
	if hasMore {
		// O cursor é o do último entregue.
		for i := next - 1; i >= start; i-- {
			if bytes.Equal(f.events[i], page[len(page)-1]) {
				next = i + 1
				break
			}
		}
	}
	onEmpty := f.OnEmpty
	f.mu.Unlock()
	if len(page) == 0 && onEmpty != nil {
		onEmpty()
	}
	if page == nil {
		page = []json.RawMessage{}
	}
	JSON(w, 200, map[string]any{"data": page, "meta": map[string]any{"requestId": "r", "nextCursor": Cursor(next), "hasMore": hasMore}})
}

// Timing é a espera de mentira: registra o pedido e volta na hora.
type Timing struct {
	mu     sync.Mutex
	sleeps []time.Duration
}

// Sleep registra a espera.
func (t *Timing) Sleep(_ context.Context, d time.Duration) {
	t.mu.Lock()
	t.sleeps = append(t.sleeps, d)
	t.mu.Unlock()
}

// Random devolve 1 (o recuo inteiro, sem variação).
func (*Timing) Random() float64 { return 1 }

// Sleeps são as esperas pedidas.
func (t *Timing) Sleeps() []time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.sleeps)
}

// Log captura o registro do SDK.
type Log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Logger devolve o slog que escreve no buffer.
func (l *Log) Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(writer{l}, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type writer struct{ l *Log }

func (w writer) Write(p []byte) (int, error) {
	w.l.mu.Lock()
	defer w.l.mu.Unlock()
	return w.l.buf.Write(p)
}

// Text é tudo o que foi registrado.
func (l *Log) Text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
