package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/rastrear2/selapay-sdk-go/api"
)

// EndpointClient é o que o Sync usa do cliente. *api.ClientWithResponses o
// satisfaz.
type EndpointClient interface {
	GetMeWithResponse(ctx context.Context, reqEditors ...api.RequestEditorFn) (*api.GetMeResult, error)
	ListWebhookEndpointsWithResponse(ctx context.Context, applicationID api.ApplicationId, params *api.ListWebhookEndpointsParams, reqEditors ...api.RequestEditorFn) (*api.ListWebhookEndpointsResult, error)
	CreateWebhookEndpointWithResponse(ctx context.Context, applicationID api.ApplicationId, body api.CreateWebhookEndpointJSONRequestBody, reqEditors ...api.RequestEditorFn) (*api.CreateWebhookEndpointResult, error)
	GetWebhookEndpointWithResponse(ctx context.Context, applicationID api.ApplicationId, endpointID api.EndpointId, reqEditors ...api.RequestEditorFn) (*api.GetWebhookEndpointResult, error)
	UpdateWebhookEndpointWithResponse(ctx context.Context, applicationID api.ApplicationId, endpointID api.EndpointId, body api.UpdateWebhookEndpointJSONRequestBody, reqEditors ...api.RequestEditorFn) (*api.UpdateWebhookEndpointResult, error)
}

// SyncOptions é o que o Sync quer do endpoint.
type SyncOptions struct {
	URL    string
	Events []api.EventType
	// Environment e ApplicationID só com a sessão do painel: a chave de
	// API já diz os dois.
	Environment   api.Environment
	ApplicationID uuid.UUID
	Description   string
	// Logger recebe só o id do endpoint e o código (padrão: slog.Default()).
	Logger *slog.Logger
}

// APIError é o erro de uma chamada da API, sem corpo nem credencial.
type APIError struct {
	Status    int
	Code      string
	RequestID string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("selapay: a API respondeu %d", e.Status)
	}
	return fmt.Sprintf("selapay: a API respondeu %d %s", e.Status, e.Code)
}

type problem struct {
	Code       string     `json:"code"`
	RequestID  string     `json:"requestId"`
	ExistingID *uuid.UUID `json:"existingId"`
}

func apiError(status int, body []byte) (*APIError, problem) {
	var p problem
	_ = json.Unmarshal(body, &p)
	return &APIError{Status: status, Code: p.Code, RequestID: p.RequestID}, p
}

// codeURLTaken é o 409 da URL já cadastrada na application e no ambiente.
const codeURLTaken = "webhook_endpoint_url_taken"

func sameTypes(a, b []api.EventType) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// Sync cria ou ajusta o endpoint desta URL na application da chave, para
// rodar na subida do sistema:
//
//   - a mesma URL com outros eventos: ajusta os eventos;
//   - desligada pela plataforma (failing_too_long, application_archived) ou
//     à mão (manual): não religa e avisa no log;
//   - não existe: cria; se outra instância criou ao mesmo tempo (409
//     webhook_endpoint_url_taken), ajusta a que ficou;
//   - nunca apaga nem mexe em endpoint de outra URL.
//
// O segredo de assinatura é o da application (spec 008) e não sai daqui.
func Sync(ctx context.Context, c EndpointClient, o SyncOptions) (api.WebhookEndpoint, error) {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	me, err := c.GetMeWithResponse(ctx)
	if err != nil {
		return api.WebhookEndpoint{}, err
	}
	if me.JSON200 == nil {
		e, _ := apiError(me.StatusCode(), me.Body)
		return api.WebhookEndpoint{}, e
	}
	appID, env := o.ApplicationID, o.Environment
	if k := me.JSON200.Data.ApiKey; k != nil {
		appID, env = k.ApplicationId, k.Environment
	}
	if env == "" {
		env = me.JSON200.Data.Environment
	}
	if appID == uuid.Nil {
		return api.WebhookEndpoint{}, errors.New("selapay: sync sem a application (use a chave de API da application, ou passe ApplicationID)")
	}

	found, err := findByURL(ctx, c, appID, env, o.URL)
	if err != nil {
		return api.WebhookEndpoint{}, err
	}
	if found == nil {
		body := api.CreateWebhookEndpointJSONRequestBody{Id: uuid.Must(uuid.NewV7()), Environment: env, Url: o.URL, EventTypes: o.Events}
		if o.Description != "" {
			d := o.Description
			body.Description = &d
		}
		created, err := c.CreateWebhookEndpointWithResponse(ctx, appID, body)
		if err != nil {
			return api.WebhookEndpoint{}, err
		}
		if created.JSON201 != nil {
			log.InfoContext(ctx, "sela: endpoint de webhook criado", slog.String("endpointId", created.JSON201.Data.Id.String()))
			return created.JSON201.Data, nil
		}
		if created.JSON200 != nil {
			return created.JSON200.Data, nil
		}
		e, p := apiError(created.StatusCode(), created.Body)
		if e.Status != 409 || p.Code != codeURLTaken || p.ExistingID == nil {
			return api.WebhookEndpoint{}, e
		}
		existing, err := c.GetWebhookEndpointWithResponse(ctx, appID, *p.ExistingID)
		if err != nil {
			return api.WebhookEndpoint{}, err
		}
		if existing.JSON200 == nil {
			e, _ := apiError(existing.StatusCode(), existing.Body)
			return api.WebhookEndpoint{}, e
		}
		ep := existing.JSON200.Data
		found = &ep
	}

	if found.Status == api.WebhookEndpointStatusDisabled {
		reason := "disabled"
		if found.DisabledReason != nil {
			reason = string(*found.DisabledReason)
		}
		log.WarnContext(ctx, "sela: o endpoint está desligado e não é religado pelo sync",
			slog.String("endpointId", found.Id.String()), slog.String("code", reason))
		return *found, nil
	}
	if sameTypes(found.EventTypes, o.Events) {
		return *found, nil
	}
	types := slices.Clone(o.Events)
	updated, err := c.UpdateWebhookEndpointWithResponse(ctx, appID, found.Id, api.UpdateWebhookEndpointJSONRequestBody{EventTypes: &types})
	if err != nil {
		return api.WebhookEndpoint{}, err
	}
	if updated.JSON200 == nil {
		e, _ := apiError(updated.StatusCode(), updated.Body)
		return api.WebhookEndpoint{}, e
	}
	log.InfoContext(ctx, "sela: eventos do endpoint ajustados", slog.String("endpointId", found.Id.String()))
	return updated.JSON200.Data, nil
}

func findByURL(ctx context.Context, c EndpointClient, app uuid.UUID, env api.Environment, url string) (*api.WebhookEndpoint, error) {
	limit := 100
	params := &api.ListWebhookEndpointsParams{Environment: &env, Limit: &limit}
	for {
		page, err := c.ListWebhookEndpointsWithResponse(ctx, app, params)
		if err != nil {
			return nil, err
		}
		if page.JSON200 == nil {
			e, _ := apiError(page.StatusCode(), page.Body)
			return nil, e
		}
		for _, ep := range page.JSON200.Data {
			if ep.Url == url {
				return &ep, nil
			}
		}
		next := page.JSON200.Meta.NextCursor
		if !page.JSON200.Meta.HasMore || next == nil || *next == "" {
			return nil, nil
		}
		cur := *next
		params.Cursor = &cur
	}
}
