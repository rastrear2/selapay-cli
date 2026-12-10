// Package selapay é o SDK Go da API de pagamentos (spec 033, ADR 0017).
//
// Os tipos e o cliente HTTP saem de api/openapi.yaml no pacote api
// (oapi-codegen, versão fixada no backend/tools). Este pacote é só a cola:
// o cliente com a chave no cabeçalho Authorization e o User-Agent do SDK.
// Para receber eventos sem URL pública, veja o pacote events (o agente);
// para o webhook, o pacote webhooks (Verify, Handle e Sync).
//
//	client, err := selapay.NewClient("https://api.selapay.com.br", os.Getenv("SELAPAY_API_KEY"))
//
// A URL base é sempre configurável: no white label, a API responde no
// domínio do parceiro.
package selapay

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/rastrear2/selapay-sdk-go/api"
)

// Version é a versão do SDK, que vai no User-Agent.
const Version = "0.1.0"

// UserAgent é o User-Agent padrão do SDK. A plataforma o mostra no estado
// do agente, no painel.
const UserAgent = "selapay-sdk-go/" + Version

// Option ajusta o cliente.
type Option func(*options)

type options struct {
	httpClient api.HttpRequestDoer
	userAgent  string
}

// WithHTTPClient troca o cliente HTTP (prazo próprio, teste).
func WithHTTPClient(c api.HttpRequestDoer) Option {
	return func(o *options) { o.httpClient = c }
}

// WithUserAgent põe um produto antes do User-Agent do SDK
// ("meu-sistema/1.2 selapay-sdk-go/0.1.0").
func WithUserAgent(product string) Option {
	return func(o *options) { o.userAgent = strings.TrimSpace(product) }
}

// ErrNoAPIKey é a chave vazia.
var ErrNoAPIKey = errors.New("selapay: a chave de API está vazia")

// NewClient cria o cliente tipado pelo contrato, com a chave de API da
// application (sk_test_..., sk_live_...) no cabeçalho Authorization.
func NewClient(baseURL, apiKey string, opts ...Option) (*api.ClientWithResponses, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, ErrNoAPIKey
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	ua := UserAgent
	if o.userAgent != "" {
		ua = o.userAgent + " " + UserAgent
	}
	auth := func(_ context.Context, r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+apiKey)
		r.Header.Set("User-Agent", ua)
		return nil
	}
	copts := []api.ClientOption{api.WithRequestEditorFn(auth)}
	if o.httpClient != nil {
		copts = append(copts, api.WithHTTPClient(o.httpClient))
	}
	return api.NewClientWithResponses(strings.TrimRight(baseURL, "/"), copts...)
}
