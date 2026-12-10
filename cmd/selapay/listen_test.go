package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rastrear2/selapay-sdk-go/webhooks"
)

const appID = "0198b2c4-1d2e-7f00-8000-0000000000a1"

func cursor(seq int) string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(seq))
	return "c1." + base64.RawURLEncoding.EncodeToString(b[:])
}

func seqOf(c string) int {
	b, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(c, "c1."))
	return int(binary.BigEndian.Uint64(b))
}

func eventID(seq int) string { return fmt.Sprintf("0198b2c4-1d2e-7f00-8000-%012d", seq) }

// fakeAPI é a API em httptest: getMe e o pollEvents do contrato.
type fakeAPI struct {
	mu       sync.Mutex
	env      string
	events   [][]byte
	requests int
	agents   []string
	// drop derruba as próximas n conexões do pollEvents.
	drop int
	// onPoll roda a cada leitura, com o número dela.
	onPoll func(n int)
}

func (f *fakeAPI) add(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for range n {
		seq := len(f.events) + 1
		// Ordem de chaves fora da ordem alfabética de propósito: o corpo
		// tem de chegar igual, sem ser refeito.
		f.events = append(f.events, []byte(fmt.Sprintf(`{"id":"%s", "type":"charge.received","createdAt":"2026-12-09T10:00:00Z","environment":"%s","tenantId":"0198b2c4-1d2e-7f00-8000-0000000000aa","applicationId":null,"data":{"objectType":"charge","object":{"id":"%s","amountCents":%d}}}`,
			eventID(seq), f.env, eventID(1000+seq), seq*100)))
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests++
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sk_") {
		http.Error(w, "{}", 401)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1/me":
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"actorKind": "api_key", "role": "api_key", "permissions": []string{},
			"environment": f.env, "apiKey": map[string]any{"id": appID, "applicationId": appID, "environment": f.env}}, "meta": map[string]any{"requestId": "r"}})
	case "/v1/events/feed":
		f.mu.Lock()
		if f.drop > 0 {
			f.drop--
			f.mu.Unlock()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		f.mu.Unlock()
		q := r.URL.Query()
		f.mu.Lock()
		head := len(f.events)
		start := 0
		if q.Has("after") {
			start = seqOf(q.Get("after"))
		} else if q.Get("from") == "latest" {
			start = head
		}
		page := f.events[start:head]
		if len(page) > 2 { // páginas pequenas, para a queda cair no meio da sessão
			page = page[:2]
		}
		next := start + len(page)
		f.mu.Unlock()
		raw := make([]json.RawMessage, len(page))
		for i, b := range page {
			raw[i] = b
		}
		if f.onPoll != nil {
			f.onPoll(seqOf(cursor(next)))
		}
		if len(page) == 0 {
			// A espera longa, encurtada: o teste não precisa de 25 s.
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": raw, "meta": map[string]any{"requestId": "r", "nextCursor": cursor(next), "hasMore": next < head}})
	default:
		http.Error(w, "{}", 404)
	}
}

type received struct {
	header http.Header
	body   []byte
}

// receiver é o servidor local do desenvolvedor.
type receiver struct {
	mu   sync.Mutex
	got  []received
	want int
	done chan struct{}
}

func newReceiver(want int) *receiver { return &receiver{want: want, done: make(chan struct{})} }

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.got = append(r.got, received{header: req.Header.Clone(), body: b})
	if len(r.got) == r.want {
		close(r.done)
	}
	r.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testApp(t *testing.T, env map[string]string) (*app, *syncBuffer, *syncBuffer) {
	t.Helper()
	out, errb := &syncBuffer{}, &syncBuffer{}
	return &app{stdout: out, stderr: errb, stdin: strings.NewReader(""), configDir: t.TempDir(),
		getenv:     func(k string) string { return env[k] },
		readSecret: func() (string, error) { return "", errNotTerminal }}, out, errb
}

func runListen(t *testing.T, a *app, args []string, until <-chan struct{}) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	code := make(chan int, 1)
	go func() { code <- a.run(ctx, append([]string{"listen"}, args...)) }()
	select {
	case <-until:
	case c := <-code:
		return c
	case <-time.After(20 * time.Second):
		t.Fatal("o listen não terminou a tempo")
	}
	cancel()
	return <-code
}

// printed fecha quando o receptor recebeu tudo e o listen já escreveu as
// n linhas de envio (a linha sai depois da resposta do receptor).
func printed(done <-chan struct{}, out *syncBuffer, n int) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		<-done
		for range 200 {
			if strings.Count(out.String(), "→ ") >= n {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		close(ch)
	}()
	return ch
}

func secretFromConfig(t *testing.T, a *app) string {
	t.Helper()
	c, _, err := a.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	s := c.Secrets[appID+":test"]
	if s == "" {
		t.Fatal("o segredo local não foi guardado")
	}
	return s
}

// TestListen_ForwardsSignedEvents: os eventos da sessão chegam ao servidor
// local com o mesmo corpo, o webhook-id igual ao id e a assinatura do
// segredo local, que o Verify do SDK aceita (critério 18).
func TestListen_ForwardsSignedEvents(t *testing.T) {
	api := &fakeAPI{env: "test"}
	api.add(3)
	srv := httptest.NewServer(api)
	defer srv.Close()
	rec := newReceiver(3)
	local := httptest.NewServer(rec)
	defer local.Close()

	a, out, errb := testApp(t, map[string]string{"SELAPAY_API_KEY": "sk_test_chave_da_sessao"})
	code := runListen(t, a, []string{"--forward-to", local.URL + "/webhook", "--api-url", srv.URL, "--since", "earliest"},
		printed(rec.done, out, 3))
	if code != exitOK {
		t.Fatalf("saída %d: %s", code, errb.String())
	}
	secret := secretFromConfig(t, a)
	if !strings.Contains(out.String(), "Segredo para verificar (local): "+secret) {
		t.Fatalf("o segredo não foi impresso: %s", out.String())
	}
	for i, r := range rec.got {
		// O corpo é o que a API mandou no pollEvents (o Encoder do Go
		// compacta o JSON cru, como no servidor), byte a byte.
		var sent bytes.Buffer
		_ = json.Compact(&sent, api.events[i])
		if !bytes.Equal(r.body, sent.Bytes()) {
			t.Fatalf("evento %d: o corpo mudou:\n%s\n%s", i+1, r.body, sent.Bytes())
		}
		if r.header.Get("webhook-id") != eventID(i+1) {
			t.Fatalf("webhook-id = %s", r.header.Get("webhook-id"))
		}
		if _, err := webhooks.Verify(r.body, r.header, secret); err != nil {
			t.Fatalf("evento %d não verifica: %v", i+1, err)
		}
		if !strings.Contains(out.String(), "→ charge.received "+eventID(i+1)+" 204 (") {
			t.Fatalf("sem a linha do envio: %s", out.String())
		}
	}
	if strings.Contains(out.String()+errb.String(), "sk_test_chave_da_sessao") {
		t.Fatal("a chave foi impressa")
	}
	api.mu.Lock()
	ua := api.agents[0]
	api.mu.Unlock()
	if !strings.HasPrefix(ua, "selapay-cli/") || !strings.Contains(ua, "selapay-sdk-go/") {
		t.Fatalf("User-Agent = %q", ua)
	}

	// Segunda execução: reaproveita o segredo da aplicação e do ambiente.
	api.add(1)
	rec2 := newReceiver(1)
	local2 := httptest.NewServer(rec2)
	defer local2.Close()
	a2 := *a
	out2 := &syncBuffer{}
	a2.stdout = out2
	// Começa do latest: só o que chegar depois.
	go func() {
		time.Sleep(300 * time.Millisecond)
		api.add(1)
	}()
	if code := runListen(t, &a2, []string{"--forward-to", local2.URL, "--api-url", srv.URL}, rec2.done); code != exitOK {
		t.Fatalf("segunda saída %d", code)
	}
	if secretFromConfig(t, &a2) != secret || !strings.Contains(out2.String(), secret) {
		t.Fatal("o segredo local mudou entre execuções")
	}
	if rec2.got[0].header.Get("webhook-id") != eventID(5) {
		t.Fatalf("latest entregou %s", rec2.got[0].header.Get("webhook-id"))
	}

	t.Run("o verify do SDK TypeScript aceita", func(t *testing.T) {
		dist, _ := filepath.Abs(filepath.Join("..", "..", "..", "sdk", "typescript", "dist", "index.js"))
		if p := os.Getenv("SELAPAY_SDK_TS_DIST"); p != "" {
			dist = p
		}
		node, err := exec.LookPath("node")
		if _, serr := os.Stat(dist); err != nil || serr != nil {
			t.Skipf("sem node ou sem o SDK TypeScript compilado em %s (npm --prefix sdk/typescript run build)", dist)
		}
		r := rec.got[0]
		in, _ := json.Marshal(map[string]any{"body": string(r.body), "secret": secret, "headers": map[string]string{
			"webhook-id": r.header.Get("webhook-id"), "webhook-timestamp": r.header.Get("webhook-timestamp"), "webhook-signature": r.header.Get("webhook-signature")}})
		script := `import { verifyWebhook } from ` + strconvQuote("file://"+dist) + `;
let s = ''; process.stdin.on('data', (c) => (s += c)); process.stdin.on('end', async () => {
  const x = JSON.parse(s); const ev = await verifyWebhook(x.body, x.headers, x.secret); console.log(ev.id);
});`
		cmd := exec.Command(node, "--input-type=module", "-e", script)
		cmd.Stdin = bytes.NewReader(in)
		got, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(got)) != eventID(1) {
			t.Fatalf("o verify do SDK TS recusou: %v %s", err, got)
		}
	})
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// TestListen_LiveKeyWithoutFlagRefuses: a chave de produção sem --live sai
// com erro e não faz pedido nenhum (critério 18).
func TestListen_LiveKeyWithoutFlagRefuses(t *testing.T) {
	api := &fakeAPI{env: "live"}
	srv := httptest.NewServer(api)
	defer srv.Close()
	a, _, errb := testApp(t, map[string]string{"SELAPAY_API_KEY": "sk_live_chave_de_producao"})
	code := runListen(t, a, []string{"--forward-to", "localhost:3000/webhook", "--api-url", srv.URL}, nil)
	if code == exitOK || !strings.Contains(errb.String(), liveRefusal) {
		t.Fatalf("saída %d: %s", code, errb.String())
	}
	if api.requests != 0 {
		t.Fatalf("%d pedidos com a chave de produção", api.requests)
	}
	if strings.Contains(errb.String(), "sk_live_chave_de_producao") {
		t.Fatal("a chave foi impressa")
	}
}

// TestListen_ResumesAfterNetworkDrop: a rede cai no meio da sessão e o
// listen retoma do cursor em memória, sem perder nem repetir evento
// (critério 18).
func TestListen_ResumesAfterNetworkDrop(t *testing.T) {
	api := &fakeAPI{env: "test"}
	api.add(2)
	// Depois da primeira página (2 eventos), a rede cai duas vezes (o
	// net/http repete sozinho a conexão reaproveitada uma vez) e mais 2
	// eventos chegam enquanto ela está fora.
	var once sync.Once
	api.onPoll = func(next int) {
		if next == 2 {
			once.Do(func() {
				api.mu.Lock()
				api.drop = 2
				api.mu.Unlock()
				api.add(2)
			})
		}
	}
	srv := httptest.NewServer(api)
	defer srv.Close()
	rec := newReceiver(4)
	local := httptest.NewServer(rec)
	defer local.Close()
	a, _, errb := testApp(t, map[string]string{"SELAPAY_API_KEY": "sk_test_x"})
	if code := runListen(t, a, []string{"--forward-to", local.URL, "--api-url", srv.URL, "--since", "earliest"}, rec.done); code != exitOK {
		t.Fatalf("saída %d: %s", code, errb.String())
	}
	time.Sleep(100 * time.Millisecond)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.got) != 4 {
		t.Fatalf("%d eventos entregues; quer 4", len(rec.got))
	}
	for i, r := range rec.got {
		if r.header.Get("webhook-id") != eventID(i+1) {
			t.Fatalf("ordem: %d → %s", i+1, r.header.Get("webhook-id"))
		}
	}
	if !strings.Contains(errb.String(), "falha de rede") {
		t.Fatalf("a queda não apareceu no aviso: %s", errb.String())
	}
}

func TestListen_ForwardTo(t *testing.T) {
	cases := []struct{ in, want string }{
		{"localhost:3000/webhook", "http://localhost:3000/webhook"},
		{"127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"[::1]:9000/x", "http://[::1]:9000/x"},
		{"meu-servidor.exemplo:8443/sela", "https://meu-servidor.exemplo:8443/sela"},
		{"https://localhost:3000/w", "https://localhost:3000/w"},
		{"http://dev.exemplo/w", "http://dev.exemplo/w"},
		{"ftp://x/y", ""},
		{"", ""},
	}
	for _, c := range cases {
		got, err := forwardURL(c.in)
		if (c.want == "") != (err != nil) || got != c.want {
			t.Errorf("forwardURL(%q) = %q, %v; quer %q", c.in, got, err, c.want)
		}
	}
	if _, err := parseTypes("charge.received, payout.done"); err != nil {
		t.Fatal(err)
	}
	if _, err := parseTypes("charge.inventado"); err == nil {
		t.Fatal("tipo desconhecido aceito")
	}
}

func TestListen_KeyNeverFromArguments(t *testing.T) {
	a, _, errb := testApp(t, map[string]string{})
	if code := a.run(context.Background(), []string{"listen", "--forward-to", "localhost:1", "sk_test_no_argumento"}); code != exitUsage {
		t.Fatalf("saída %d", code)
	}
	if code := a.run(context.Background(), []string{"listen", "--forward-to", "localhost:1"}); code != exitError ||
		!strings.Contains(errb.String(), "SELAPAY_API_KEY") {
		t.Fatalf("sem chave: %d %s", code, errb.String())
	}
}

func TestLogin_StoresKeyPrivately(t *testing.T) {
	a, out, _ := testApp(t, map[string]string{})
	a.stdin = strings.NewReader("sk_test_guardada\n")
	if code := a.run(context.Background(), []string{"login", "--key"}); code != exitOK {
		t.Fatalf("saída %d", code)
	}
	p, _ := a.configPath()
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("permissão %v %v", st.Mode().Perm(), err)
	}
	c, _, _ := a.loadConfig()
	if c.APIKey != "sk_test_guardada" || strings.Contains(out.String(), "sk_test_guardada") {
		t.Fatalf("login: %+v / %s", c, out.String())
	}
	// Sem --key, ou com a chave no argumento, recusa.
	for _, args := range [][]string{{"login"}, {"login", "--key", "sk_test_x"}} {
		if code := a.run(context.Background(), args); code != exitUsage {
			t.Fatalf("%v: saída %d", args, code)
		}
	}
	a.stdin = strings.NewReader("nao-e-chave\n")
	if code := a.run(context.Background(), []string{"login", "--key"}); code != exitError {
		t.Fatalf("chave inválida aceita: %d", code)
	}
}

func TestVersion(t *testing.T) {
	version, commit = "1.2.3", "abcdef1234567890"
	defer func() { version, commit = "", "" }()
	a, out, _ := testApp(t, nil)
	if code := a.run(context.Background(), []string{"version"}); code != exitOK {
		t.Fatal(code)
	}
	if !strings.HasPrefix(out.String(), "selapay 1.2.3 (commit abcdef123456,") {
		t.Fatalf("version: %s", out.String())
	}
}
