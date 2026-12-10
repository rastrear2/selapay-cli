package selapay_test

import (
	"context"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"

	selapay "github.com/rastrear2/selapay-sdk-go"
	"github.com/rastrear2/selapay-sdk-go/api"
	"github.com/rastrear2/selapay-sdk-go/events"
	"github.com/rastrear2/selapay-sdk-go/webhooks"
)

// O agente: busca os eventos na plataforma, sem URL pública. Os mesmos
// tratadores servem ao webhook. O tratador de cada tipo recebe o objeto do
// grupo dele (D11): em charge.*, a Charge, com o link de pagamento.
func Example() {
	client, err := selapay.NewClient("https://api.selapay.com.br", os.Getenv("SELAPAY_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	handlers := events.NewHandlers().
		OnCharge(api.EventTypeChargeChargeReceived, func(_ context.Context, e api.EventCharge) error {
			log.Printf("cobrança %s recebida (%d centavos, %s)", e.Data.Object.Id, e.Data.Object.AmountCents, e.Data.Object.PaymentUrl)
			return nil
		}).
		OnSubscription(api.EventTypeSubscriptionSubscriptionPastDue, func(_ context.Context, e api.EventSubscription) error {
			// e.Data.Object é a Subscription; e.Data.CycleId, o ciclo do fato.
			_ = e.Data.CycleId
			return nil
		})

	agent, err := events.NewAgent(client, handlers, events.Options{Cursor: events.NewFileCursor(".sela-cursor")})
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		if err := agent.Run(ctx); err != nil {
			log.Print(err)
		}
	}()

	// O webhook, com os mesmos tratadores.
	http.HandleFunc("/sela", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if _, err := webhooks.Handle(r.Context(), handlers, body, r.Header, os.Getenv("SELA_WEBHOOK_SECRET"), nil); err != nil {
			http.Error(w, "recusado", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	// Na subida do sistema: cria ou ajusta o endpoint desta aplicação.
	_, _ = webhooks.Sync(ctx, client, webhooks.SyncOptions{
		URL:    "https://erp.exemplo.com.br/sela",
		Events: []api.EventType{api.EventTypeChargeReceived, api.EventTypeSubscriptionPastDue},
	})
}
