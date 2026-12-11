# selapay

Receba os eventos da Sela Pay na sua máquina, sem configurar webhook.

O `selapay listen` lê os eventos da sua aplicação na API e os encaminha a um
endereço local, assinados exatamente como o webhook de produção. O seu código
verifica a assinatura do mesmo jeito nos dois casos: só o segredo muda.

## Instalar

Baixe o binário da sua plataforma na página de releases e confira a soma:

```bash
sha256sum -c SHA256SUMS --ignore-missing     # no macOS: shasum -a 256 -c SHA256SUMS --ignore-missing
chmod +x selapay_*_linux_amd64 && mv selapay_*_linux_amd64 /usr/local/bin/selapay
selapay version
```

Há binários para macOS, Linux e Windows, em amd64 e arm64. São estáticos: não
precisam de nada instalado.

## Usar

```bash
export SELAPAY_API_KEY=sk_test_...      # a chave de API da aplicação, de Teste
selapay listen --forward-to localhost:3000/webhook
```

Na primeira execução para a aplicação e o ambiente, o `selapay` gera um
segredo local e o mostra:

```
Segredo para verificar (local): whsec_...
→ charge.received 0198b2c4-... 200 (34 ms)
```

Use esse segredo no lugar do segredo de webhook da aplicação enquanto testa.
O segredo da aplicação nunca sai da plataforma.

| Opção | O que faz |
|---|---|
| `--forward-to` | Endereço que recebe os eventos. Sem esquema, usa `http://` para `localhost`, `127.0.0.1` e `::1`, e `https://` para o resto. |
| `--events` | Só estes tipos, separados por vírgula (`charge.received,subscription.past_due`). |
| `--since earliest` | Começa do evento mais antigo guardado. O padrão é `latest`: só os que chegarem daqui para a frente. |
| `--api-url` | A URL da API. No white label, a do parceiro. Também em `SELAPAY_API_URL`. |
| `--live` | Aceita a chave de Produção. Sem ele, a chave `sk_live_` é recusada antes de qualquer leitura. |

A chave nunca vai como argumento. Ela vem de `SELAPAY_API_KEY` ou do
`selapay login --key`, que a lê sem eco e a guarda em
`~/.config/selapay/config.json` (permissão 0600), junto com os segredos locais.

Cada evento sai uma vez, com prazo de 10 segundos e sem repetição: é uma
ferramenta de desenvolvimento. A posição de leitura fica só em memória.
Em produção, use o webhook ou o modo agente do SDK.

## Código

`cmd/selapay` é o CLI; `sdk/` é uma cópia do SDK Go da Sela Pay, que gera os
tipos do contrato da API. Para compilar e testar:

```bash
go test ./... && (cd sdk && go test ./...)
go build ./cmd/selapay
```

`scripts/release.sh 0.1.0` gera os binários e o `SHA256SUMS` em `dist/`.

Documentação: https://docs.selapay.com.br

## Licença

MIT. Veja o arquivo [LICENSE](LICENSE).
