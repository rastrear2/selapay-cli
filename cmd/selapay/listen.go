package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	selapay "github.com/rastrear2/selapay-sdk-go"
	"github.com/rastrear2/selapay-sdk-go/api"
	"github.com/rastrear2/selapay-sdk-go/events"
	"github.com/rastrear2/selapay-sdk-go/webhooks"
)

// defaultAPIURL é a API da plataforma; no white label, use --api-url.
const defaultAPIURL = "https://api.selapay.com.br"

// forwardTimeout é o prazo de cada envio ao endereço local (o mesmo do webhook).
const forwardTimeout = 10 * time.Second

// liveRefusal é a recusa da chave de produção sem --live.
const liveRefusal = "esta é uma chave de produção; use --live se quer mesmo os eventos reais nesta máquina"

// forwardURL completa o endereço: sem esquema, http:// para a própria
// máquina (localhost, 127.0.0.1, ::1) e https:// para o resto.
func forwardURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("--forward-to é obrigatório (por exemplo, localhost:3000/webhook)")
	}
	if !strings.Contains(raw, "://") {
		host := raw
		if i := strings.IndexAny(host, "/?#"); i >= 0 {
			host = host[:i]
		}
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			raw = "http://" + raw
		} else {
			raw = "https://" + raw
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("--forward-to inválido: %q (use http:// ou https://)", raw)
	}
	return u.String(), nil
}

func parseTypes(s string) ([]api.EventType, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var out []api.EventType
	for part := range strings.SplitSeq(s, ",") {
		t := api.EventType(strings.TrimSpace(part))
		if !t.Valid() {
			return nil, fmt.Errorf("tipo de evento desconhecido: %q", t)
		}
		out = append(out, t)
	}
	return out, nil
}

// sessionCursor é o cursor do listen: só em memória (o listen não guarda
// a posição entre execuções) e sem disputa, porque é um processo só.
type sessionCursor struct{ *events.MemoryCursor }

func (sessionCursor) Lock(context.Context) (func(context.Context) error, error) {
	return func(context.Context) error { return nil }, nil
}

func (a *app) listen(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	forwardTo := fs.String("forward-to", "", "endereço que recebe os eventos (localhost:3000/webhook)")
	eventsFlag := fs.String("events", "", "só estes tipos, separados por vírgula (padrão: todos)")
	apiURL := fs.String("api-url", "", "URL da API (padrão: "+defaultAPIURL+"; no white label, a do parceiro)")
	live := fs.Bool("live", false, "aceita a chave de produção (eventos reais nesta máquina)")
	since := fs.String("since", "latest", "latest (só os novos) ou earliest (desde o mais antigo guardado)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(a.stderr, "selapay listen não recebe argumentos soltos; a chave vem de SELAPAY_API_KEY ou do selapay login")
		return exitUsage
	}
	target, err := forwardURL(*forwardTo)
	if err != nil {
		fmt.Fprintln(a.stderr, "selapay:", err)
		return exitUsage
	}
	types, err := parseTypes(*eventsFlag)
	if err != nil {
		fmt.Fprintln(a.stderr, "selapay:", err)
		return exitUsage
	}
	start := api.PollEventsParamsFrom(*since)
	if start != api.Latest && start != api.Earliest {
		fmt.Fprintln(a.stderr, "selapay: --since aceita latest ou earliest")
		return exitUsage
	}

	cfg, cfgPath, err := a.loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	key := strings.TrimSpace(a.getenv("SELAPAY_API_KEY"))
	if key == "" {
		key = cfg.APIKey
	}
	if key == "" {
		return a.fail("sem chave de API: defina SELAPAY_API_KEY ou rode selapay login --key")
	}
	keyEnv, ok := keyEnvironment(key)
	if !ok {
		return a.fail("a chave de API não começa com sk_test_ nem sk_live_")
	}
	// A recusa vem antes de qualquer pedido: nada é lido com a chave de produção.
	if keyEnv == "live" && !*live {
		return a.fail("%s", liveRefusal)
	}
	base := *apiURL
	if base == "" {
		base = a.getenv("SELAPAY_API_URL")
	}
	if base == "" {
		base = defaultAPIURL
	}

	opts := []selapay.Option{selapay.WithUserAgent(userAgent())}
	if a.httpClient != nil {
		opts = append(opts, selapay.WithHTTPClient(a.httpClient))
	}
	client, err := selapay.NewClient(base, key, opts...)
	if err != nil {
		return a.fail("%v", err)
	}
	me, err := client.GetMeWithResponse(ctx)
	if err != nil {
		return a.fail("não foi possível falar com a API em %s: %v", base, err)
	}
	if me.JSON200 == nil {
		return a.fail("a API recusou a chave (%d)", me.StatusCode())
	}
	k := me.JSON200.Data.ApiKey
	if k == nil {
		return a.fail("use a chave de API de uma aplicação")
	}
	slot := k.ApplicationId.String() + ":" + string(k.Environment)
	secret := cfg.Secrets[slot]
	if secret == "" {
		if secret, err = webhooks.NewSecret(); err != nil {
			return a.fail("não foi possível gerar o segredo local: %v", err)
		}
		if cfg.Secrets == nil {
			cfg.Secrets = map[string]string{}
		}
		cfg.Secrets[slot] = secret
		if err := saveConfig(cfgPath, cfg); err != nil {
			return a.fail("não foi possível gravar o segredo local: %v", err)
		}
	}
	envLabel := map[api.Environment]string{"test": "Teste", "live": "Produção"}[k.Environment]
	fmt.Fprintf(a.stdout, "Segredo para verificar (local): %s\n", secret)
	fmt.Fprintf(a.stdout, "Encaminhando os eventos de %s (aplicação %s) para %s. Ctrl+C para sair.\n", envLabel, k.ApplicationId, target)
	if keyEnv == "live" {
		fmt.Fprintln(a.stdout, "Atenção: são eventos reais de produção.")
	}

	fw := &forwarder{out: a.stdout, target: target, secret: secret,
		client: &http.Client{Timeout: forwardTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	handlers := events.NewHandlers().OnAny(fw.forward)
	logger := slog.New(slog.NewTextHandler(a.stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	agent, err := events.NewAgent(client, handlers, events.Options{
		Cursor:    sessionCursor{events.NewMemoryCursor("")},
		StartFrom: start,
		Types:     types,
		Logger:    logger,
		// O listen não guarda posição: se a retenção apagar o cursor, segue
		// dos novos.
		OnGap: func(context.Context) (events.GapDecision, error) {
			return events.GapDecision{ResumeFrom: api.Latest}, nil
		},
	})
	if err != nil {
		return a.fail("%v", err)
	}
	err = agent.Run(ctx)
	var fatal *events.FatalError
	switch {
	case errors.As(err, &fatal):
		return a.fail("a API recusou a leitura dos eventos (%d %s)", fatal.Status, fatal.Code)
	case err != nil:
		return a.fail("%v", err)
	}
	fmt.Fprintln(a.stdout, "Encerrado.")
	return exitOK
}

// forwarder entrega cada evento ao endereço local, como o webhook de
// produção: o mesmo corpo, webhook-id igual ao id do evento e a assinatura
// com o segredo local. Não repete: é ferramenta de desenvolvimento.
type forwarder struct {
	mu     sync.Mutex
	out    io.Writer
	target string
	secret string
	client *http.Client
}

func (f *forwarder) forward(ctx context.Context, e api.Event) error {
	m, err := events.MetaOf(e)
	if err != nil {
		return nil
	}
	body, err := e.MarshalJSON()
	if err != nil {
		return nil
	}
	h, err := webhooks.SignedHeaders(f.secret, m.ID, time.Now(), body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header = h
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent())
	began := time.Now()
	res, err := f.client.Do(req)
	ms := time.Since(began).Milliseconds()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil {
		fmt.Fprintf(f.out, "→ %s %s erro: %v (%d ms)\n", m.Type, m.ID, err, ms)
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	_ = res.Body.Close()
	fmt.Fprintf(f.out, "→ %s %s %d (%d ms)\n", m.Type, m.ID, res.StatusCode, ms)
	return nil
}
