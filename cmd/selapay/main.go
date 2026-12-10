// Comando selapay: a linha de comando da plataforma de pagamentos (spec
// 033, D13). O selapay listen lê os eventos da sua aplicação sem URL
// pública e os encaminha a um endereço local, assinados como o webhook de
// produção, com um segredo local.
//
//	export SELAPAY_API_KEY=sk_test_...      # ou: selapay login --key
//	selapay listen --forward-to localhost:3000/webhook
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := newApp().run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
