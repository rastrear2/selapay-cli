package webhooks_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/rastrear2/selapay-sdk-go/api"
	"github.com/rastrear2/selapay-sdk-go/events"
	"github.com/rastrear2/selapay-sdk-go/webhooks"
)

// O vetor publicado do Standard Webhooks.
const (
	vectorSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" // gitleaks:allow (vetor público do Standard Webhooks)
	vectorID     = "msg_p5jXN8AQM9LWM0D4loKWxJek"
	vectorTS     = int64(1614265330)
	vectorBody   = `{"test": 2432232314}`
	vectorSig    = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
)

func hdr(id string, ts int64, sig string) http.Header {
	h := http.Header{}
	h.Set("webhook-id", id)
	h.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	h.Set("webhook-signature", sig)
	return h
}

func at(ts int64) webhooks.VerifyOption {
	return webhooks.WithNow(func() time.Time { return time.Unix(ts, 0) })
}

func mustSign(t *testing.T, secret, id string, ts int64, body string) string {
	t.Helper()
	s, err := webhooks.Sign(secret, id, ts, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestVerify cobre o critério 10 no SDK Go.
func TestVerify(t *testing.T) {
	other := "whsec_" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	// O segredo antigo (spec 008) em base64 URL, sem preenchimento.
	urlSecret := "whsec_" + base64.RawURLEncoding.EncodeToString(append([]byte{0xfb, 0xff, 0xfe}, bytes.Repeat([]byte{0xbf}, 29)...))
	both := mustSign(t, other, vectorID, vectorTS, vectorBody) + " " + vectorSig
	cases := []struct {
		name   string
		body   string
		header http.Header
		secret string
		now    int64
		want   webhooks.Code // "" aceita
	}{
		{"vetor publicado", vectorBody, hdr(vectorID, vectorTS, vectorSig), vectorSecret, vectorTS, ""},
		{"duas assinaturas, a segunda confere", vectorBody, hdr(vectorID, vectorTS, both), vectorSecret, vectorTS, ""},
		{"duas assinaturas, a primeira confere", vectorBody, hdr(vectorID, vectorTS, both), other, vectorTS, ""},
		{"segredo em base64 URL", `{"id":"evt"}`, hdr("evt", vectorTS, mustSign(t, urlSecret, "evt", vectorTS, `{"id":"evt"}`)), urlSecret, vectorTS, ""},
		{"no limite de 5 minutos", vectorBody, hdr(vectorID, vectorTS, vectorSig), vectorSecret, vectorTS + 300, ""},
		{"301 s depois", vectorBody, hdr(vectorID, vectorTS, vectorSig), vectorSecret, vectorTS + 301, webhooks.CodeTimestampOutOfRange},
		{"301 s antes", vectorBody, hdr(vectorID, vectorTS, vectorSig), vectorSecret, vectorTS - 301, webhooks.CodeTimestampOutOfRange},
		{"corpo alterado", `{"test": 2432232315}`, hdr(vectorID, vectorTS, vectorSig), vectorSecret, vectorTS, webhooks.CodeInvalidSignature},
		{"versão desconhecida", vectorBody, hdr(vectorID, vectorTS, "v2,"+vectorSig[3:]), vectorSecret, vectorTS, webhooks.CodeInvalidSignature},
		{"cabeçalho faltando", vectorBody, http.Header{"Webhook-Id": {vectorID}}, vectorSecret, vectorTS, webhooks.CodeMissingHeaders},
		{"segredo sem prefixo", vectorBody, hdr(vectorID, vectorTS, vectorSig), "sem-prefixo", vectorTS, webhooks.CodeInvalidSecret},
		{"segredo curto", vectorBody, hdr(vectorID, vectorTS, vectorSig), "whsec_AAAA", vectorTS, webhooks.CodeInvalidSecret},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := webhooks.Verify([]byte(c.body), c.header, c.secret, at(c.now))
			var ve *webhooks.VerificationError
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("recusou: %v", err)
			case c.want != "" && (!errors.As(err, &ve) || ve.Code != c.want):
				t.Fatalf("erro = %v; quer %s", err, c.want)
			}
		})
	}
}

func TestSign_MatchesVectorAndNewSecret(t *testing.T) {
	if got := mustSign(t, vectorSecret, vectorID, vectorTS, vectorBody); got != vectorSig {
		t.Fatalf("Sign = %s", got)
	}
	s, err := webhooks.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(s[len("whsec_"):])
	if err != nil || len(raw) != 32 {
		t.Fatalf("segredo: %d bytes, %v", len(raw), err)
	}
	h, err := webhooks.SignedHeaders(s, "evt-1", time.Now(), []byte(`{"id":"evt-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := webhooks.Verify([]byte(`{"id":"evt-1"}`), h, s); err != nil {
		t.Fatalf("o que o Sign assina, o Verify aceita: %v", err)
	}
}

func TestHandle_DedupeAndDispatch(t *testing.T) {
	ctx := context.Background()
	secret := "whsec_" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	var seen []string
	hs := events.NewHandlers().OnCharge(api.EventTypeChargeChargeReceived, func(_ context.Context, e api.EventCharge) error {
		seen = append(seen, e.Id.String())
		return nil
	})
	id := "0198b2c4-1d2e-7f00-8000-000000000001"
	body := `{"id":"` + id + `","type":"charge.received","data":{"objectType":"charge","object":{}}}`
	h, _ := webhooks.SignedHeaders(secret, id, time.Now(), []byte(body))
	d := events.NewMemoryDedupe(0)
	for i, want := range []bool{true, false} {
		r, err := webhooks.Handle(ctx, hs, []byte(body), h, secret, d)
		if err != nil || r.Handled != want {
			t.Fatalf("chamada %d: handled=%v err=%v", i+1, r.Handled, err)
		}
	}
	if len(seen) != 1 || seen[0] != id {
		t.Fatalf("tratados: %v", seen)
	}
	// Tipo sem tratador conclui sem erro.
	other := `{"id":"evt-2","type":"payout.done","data":{}}`
	h2, _ := webhooks.SignedHeaders(secret, "evt-2", time.Now(), []byte(other))
	if r, err := webhooks.Handle(ctx, hs, []byte(other), h2, secret, nil); err != nil || r.Handled {
		t.Fatalf("sem tratador: %+v %v", r, err)
	}
	// A falha do tratador sobe (o webhook responde 5xx e a plataforma repete).
	boom := events.NewHandlers().OnAny(func(context.Context, api.Event) error { return errors.New("fora") })
	if _, err := webhooks.Handle(ctx, boom, []byte(other), h2, secret, nil); err == nil {
		t.Fatal("a falha do tratador devia subir")
	}
}
