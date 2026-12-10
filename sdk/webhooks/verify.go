// Package webhooks é o webhook de saída do lado de quem recebe (spec 008
// e 033): a verificação da assinatura Standard Webhooks (Verify), o
// tratamento com os mesmos tratadores do agente (Handle) e o ajuste do
// endpoint da application na subida do sistema (Sync). Sign e NewSecret
// assinam como a plataforma, para o selapay listen e para os testes.
package webhooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rastrear2/selapay-sdk-go/api"
)

// Cabeçalhos do Standard Webhooks.
const (
	HeaderID        = "webhook-id"
	HeaderTimestamp = "webhook-timestamp"
	HeaderSignature = "webhook-signature"
)

// SecretPrefix é o prefixo do segredo de assinatura.
const SecretPrefix = "whsec_"

// DefaultTolerance é a diferença aceita no webhook-timestamp (5 minutos,
// para os dois lados).
const DefaultTolerance = 5 * time.Minute

// Code diz por que a verificação recusou o webhook. Nunca leva o segredo
// nem o corpo.
type Code string

// Motivos da recusa.
const (
	CodeMissingHeaders        Code = "missing_headers"
	CodeInvalidSecret         Code = "invalid_secret"
	CodeTimestampOutOfRange   Code = "timestamp_out_of_range"
	CodeInvalidSignature      Code = "invalid_signature"
	CodeInvalidBody           Code = "invalid_body"
	minSecretBytes                 = 16
	signatureVersion               = "v1"
	signatureVersionSeparator      = ","
)

// VerificationError é o webhook que não passou na verificação: responda
// 400 e não trate.
type VerificationError struct{ Code Code }

func (e *VerificationError) Error() string { return "selapay: webhook recusado: " + string(e.Code) }

// VerifyOption ajusta a verificação.
type VerifyOption func(*verifyOptions)

type verifyOptions struct {
	tolerance time.Duration
	now       func() time.Time
}

// WithTolerance troca a tolerância do webhook-timestamp.
func WithTolerance(d time.Duration) VerifyOption { return func(o *verifyOptions) { o.tolerance = d } }

// WithNow troca o relógio (testes).
func WithNow(now func() time.Time) VerifyOption { return func(o *verifyOptions) { o.now = now } }

// decodeBase64 aceita base64 comum ou URL, com ou sem preenchimento (o
// segredo antigo da spec 008 é URL).
func decodeBase64(s string) ([]byte, bool) {
	s = strings.TrimRight(strings.NewReplacer("-", "+", "_", "/").Replace(s), "=")
	b, err := base64.RawStdEncoding.DecodeString(s)
	return b, err == nil
}

func secretKey(secret string) ([]byte, error) {
	body, ok := strings.CutPrefix(secret, SecretPrefix)
	if !ok {
		return nil, &VerificationError{Code: CodeInvalidSecret}
	}
	key, ok := decodeBase64(body)
	if !ok || len(key) < minSecretBytes {
		return nil, &VerificationError{Code: CodeInvalidSecret}
	}
	return key, nil
}

func mac(key []byte, id, ts string, body []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(id))
	h.Write([]byte("."))
	h.Write([]byte(ts))
	h.Write([]byte("."))
	h.Write(body)
	return h.Sum(nil)
}

// Verify confere o webhook (Standard Webhooks) e devolve o evento tipado:
//
//   - aceita o segredo whsec_ em base64 comum e em base64 URL;
//   - aceita várias assinaturas no cabeçalho, como na troca do segredo;
//   - recusa webhook-timestamp fora de 5 minutos (para os dois lados);
//   - compara em tempo constante (hmac.Equal).
//
// Passe o corpo cru, como chegou: o JSON refeito muda os bytes e a
// assinatura não confere. O erro é sempre *VerificationError.
func Verify(body []byte, header http.Header, secret string, opts ...VerifyOption) (api.Event, error) {
	o := verifyOptions{tolerance: DefaultTolerance, now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	id, ts, sigs := header.Get(HeaderID), header.Get(HeaderTimestamp), header.Get(HeaderSignature)
	sec, convErr := strconv.ParseInt(ts, 10, 64)
	if id == "" || sigs == "" || convErr != nil || sec < 0 {
		return api.Event{}, &VerificationError{Code: CodeMissingHeaders}
	}
	key, err := secretKey(secret)
	if err != nil {
		return api.Event{}, err
	}
	if diff := o.now().Sub(time.Unix(sec, 0)); diff > o.tolerance || diff < -o.tolerance {
		return api.Event{}, &VerificationError{Code: CodeTimestampOutOfRange}
	}
	want := mac(key, id, ts, body)
	valid := false
	for part := range strings.SplitSeq(sigs, " ") {
		version, value, ok := strings.Cut(part, signatureVersionSeparator)
		if !ok || version != signatureVersion {
			continue
		}
		if got, ok := decodeBase64(value); ok && hmac.Equal(got, want) {
			valid = true
		}
	}
	if !valid {
		return api.Event{}, &VerificationError{Code: CodeInvalidSignature}
	}
	var ev api.Event
	if !json.Valid(body) {
		return api.Event{}, &VerificationError{Code: CodeInvalidBody}
	}
	if err := ev.UnmarshalJSON(bytes.Clone(body)); err != nil {
		return api.Event{}, &VerificationError{Code: CodeInvalidBody}
	}
	return ev, nil
}

// Sign assina como a plataforma: devolve o valor do webhook-signature
// ("v1,<base64>") de id.timestamp.corpo com o segredo whsec_.
func Sign(secret, id string, timestamp int64, body []byte) (string, error) {
	key, err := secretKey(secret)
	if err != nil {
		return "", err
	}
	return signatureVersion + signatureVersionSeparator +
		base64.StdEncoding.EncodeToString(mac(key, id, strconv.FormatInt(timestamp, 10), body)), nil
}

// SignedHeaders monta os três cabeçalhos do Standard Webhooks.
func SignedHeaders(secret, id string, at time.Time, body []byte) (http.Header, error) {
	ts := at.Unix()
	sig, err := Sign(secret, id, ts, body)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set(HeaderID, id)
	h.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	h.Set(HeaderSignature, sig)
	return h, nil
}

// NewSecret gera um segredo whsec_ de 32 bytes aleatórios (base64 comum).
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return SecretPrefix + base64.StdEncoding.EncodeToString(b), nil
}
