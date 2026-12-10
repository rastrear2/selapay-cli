package webhooks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	selapay "github.com/rastrear2/selapay-sdk-go"
	"github.com/rastrear2/selapay-sdk-go/api"
	"github.com/rastrear2/selapay-sdk-go/internal/fake"
	"github.com/rastrear2/selapay-sdk-go/webhooks"
)

const app = "0198b2c4-1d2e-7f00-8000-0000000000a1"
const url = "https://erp.exemplo.com.br/sela"

type endpoint struct {
	ID             string   `json:"id"`
	ApplicationID  string   `json:"applicationId"`
	Environment    string   `json:"environment"`
	URL            string   `json:"url"`
	EventTypes     []string `json:"eventTypes"`
	Status         string   `json:"status"`
	DisabledReason *string  `json:"disabledReason"`
	Description    *string  `json:"description"`
	CreatedAt      string   `json:"createdAt"`
	DisabledAt     *string  `json:"disabledAt"`
	CreatedBy      any      `json:"createdBy"`
}

// server são os endpoints da application, com a URL única por ambiente (D10).
type server struct {
	mu        sync.Mutex
	endpoints []*endpoint
	calls     []string
	// gate segura as listagens até as duas chegarem (sync simultâneo).
	gate func()
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.calls = append(s.calls, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	base := "/v1/applications/" + app + "/webhook-endpoints"
	switch {
	case r.URL.Path == "/v1/me":
		fake.JSON(w, 200, map[string]any{"data": map[string]any{"actorKind": "api_key", "role": "api_key", "permissions": []string{},
			"apiKey": map[string]any{"id": app, "applicationId": app, "environment": "live"}, "environment": "live"}, "meta": map[string]any{"requestId": "r"}})
	case r.URL.Path == base && r.Method == http.MethodGet:
		s.mu.Lock()
		var out []*endpoint
		for _, e := range s.endpoints {
			if e.Environment == r.URL.Query().Get("environment") {
				out = append(out, e)
			}
		}
		gate := s.gate
		s.mu.Unlock()
		if out == nil {
			out = []*endpoint{}
		}
		if gate != nil {
			gate()
		}
		fake.JSON(w, 200, map[string]any{"data": out, "meta": map[string]any{"requestId": "r", "limit": 100, "hasMore": false, "nextCursor": nil}})
	case r.URL.Path == base && r.Method == http.MethodPost:
		var b endpoint
		_ = json.NewDecoder(r.Body).Decode(&b)
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, e := range s.endpoints {
			if e.URL == b.URL && e.Environment == b.Environment {
				fake.Problem(w, 409, "webhook_endpoint_url_taken", map[string]any{"existingId": e.ID})
				return
			}
		}
		e := &endpoint{ID: b.ID, ApplicationID: app, Environment: b.Environment, URL: b.URL, EventTypes: b.EventTypes, Status: "enabled", CreatedAt: "2026-12-09T10:00:00Z"}
		s.endpoints = append(s.endpoints, e)
		fake.JSON(w, 201, map[string]any{"data": e, "meta": map[string]any{"requestId": "r"}})
	default:
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, e := range s.endpoints {
			if r.URL.Path != base+"/"+e.ID {
				continue
			}
			if r.Method == http.MethodPatch {
				var b struct {
					EventTypes []string `json:"eventTypes"`
					Status     *string  `json:"status"`
				}
				_ = json.NewDecoder(r.Body).Decode(&b)
				if b.Status != nil {
					fake.Problem(w, 400, "o sync nunca religa", nil)
					return
				}
				if b.EventTypes != nil {
					e.EventTypes = b.EventTypes
				}
			}
			fake.JSON(w, 200, map[string]any{"data": e, "meta": map[string]any{"requestId": "r"}})
			return
		}
		fake.Problem(w, 404, "not_found", nil)
	}
}

func (s *server) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func client(t *testing.T, s *server) *api.ClientWithResponses {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c, err := selapay.NewClient(srv.URL, "sk_live_x")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func types(ts ...string) []api.EventType {
	out := make([]api.EventType, len(ts))
	for i, t := range ts {
		out[i] = api.EventType(t)
	}
	return out
}

// TestSync cobre o critério 13 no SDK Go.
func TestSync_CreatesAdjustsAndLeavesOtherURLs(t *testing.T) {
	ctx := context.Background()
	s := &server{endpoints: []*endpoint{{ID: "0198b2c4-1d2e-7f00-8000-0000000000e0", ApplicationID: app, Environment: "live",
		URL: "https://outro.exemplo", EventTypes: []string{"payout.done"}, Status: "enabled", CreatedAt: "2026-12-09T10:00:00Z"}}}
	c := client(t, s)
	log := &fake.Log{}
	steps := []struct {
		name      string
		events    []api.EventType
		wantPatch int
		wantPost  int
	}{
		{"cria", types("charge.received"), 0, 1},
		{"mesma lista, nada muda", types("charge.received"), 0, 1},
		{"ajusta os eventos", types("charge.received", "subscription.past_due"), 1, 1},
	}
	var id api.Id
	for _, st := range steps {
		got, err := webhooks.Sync(ctx, c, webhooks.SyncOptions{URL: url, Events: st.events, Logger: log.Logger()})
		if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if got.Url != url || got.Environment != "live" || !slices.Equal(got.EventTypes, st.events) {
			t.Fatalf("%s: %+v", st.name, got)
		}
		if id == (api.Id{}) {
			id = got.Id
		} else if got.Id != id {
			t.Fatalf("%s: outro endpoint", st.name)
		}
		if s.count("PATCH") != st.wantPatch || s.count("POST") != st.wantPost {
			t.Fatalf("%s: chamadas %v", st.name, s.calls)
		}
	}
	if len(s.endpoints) != 2 || !slices.Equal(s.endpoints[0].EventTypes, []string{"payout.done"}) {
		t.Fatal("a outra URL ficou como estava")
	}
}

func TestSync_DoesNotReenableDisabled(t *testing.T) {
	for _, reason := range []string{"manual", "failing_too_long", "application_archived"} {
		t.Run(reason, func(t *testing.T) {
			r := reason
			s := &server{endpoints: []*endpoint{{ID: "0198b2c4-1d2e-7f00-8000-0000000000e1", ApplicationID: app, Environment: "live", URL: url,
				EventTypes: []string{"charge.paid"}, Status: "disabled", DisabledReason: &r, CreatedAt: "2026-12-09T10:00:00Z"}}}
			log := &fake.Log{}
			got, err := webhooks.Sync(context.Background(), client(t, s), webhooks.SyncOptions{URL: url, Events: types("charge.received"), Logger: log.Logger()})
			if err != nil || got.Status != api.WebhookEndpointStatusDisabled {
				t.Fatalf("%+v %v", got, err)
			}
			if s.count("PATCH")+s.count("POST") != 0 || !slices.Equal(s.endpoints[0].EventTypes, []string{"charge.paid"}) {
				t.Fatalf("mexeu no desligado: %v", s.calls)
			}
			if !strings.Contains(log.Text(), reason) {
				t.Fatalf("não avisou o motivo %s", reason)
			}
		})
	}
}

func TestSync_ConcurrentEndsWithOneEndpoint(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(2)
	s := &server{}
	// As duas listam antes de qualquer criação: as duas tentam criar.
	s.gate = func() { wg.Done(); wg.Wait() }
	c := client(t, s)
	res := make([]api.WebhookEndpoint, 2)
	errs := make([]error, 2)
	var all sync.WaitGroup
	for i, ev := range [][]api.EventType{types("charge.received"), types("charge.received", "charge.paid")} {
		all.Add(1)
		go func() {
			defer all.Done()
			res[i], errs[i] = webhooks.Sync(context.Background(), c, webhooks.SyncOptions{URL: url, Events: ev, Logger: (&fake.Log{}).Logger()})
		}()
	}
	all.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if len(s.endpoints) != 1 || res[0].Id != res[1].Id || s.count("POST") != 2 {
		t.Fatalf("endpoints=%d ids=%v/%v posts=%d", len(s.endpoints), res[0].Id, res[1].Id, s.count("POST"))
	}
}
