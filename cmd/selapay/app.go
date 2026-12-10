package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"golang.org/x/term"
)

// Códigos de saída.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// app é o comando com as dependências trocáveis nos testes.
type app struct {
	stdout, stderr io.Writer
	stdin          io.Reader
	getenv         func(string) string
	// configDir é a pasta da configuração ("" usa a padrão).
	configDir string
	// readSecret lê a chave sem eco no terminal.
	readSecret func() (string, error)
	// httpClient é o cliente da API (nil: o padrão, sem prazo próprio).
	httpClient *http.Client
}

func newApp() *app {
	return &app{
		stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, getenv: os.Getenv,
		readSecret: func() (string, error) {
			fd := int(os.Stdin.Fd())
			if !term.IsTerminal(fd) {
				return "", errNotTerminal
			}
			b, err := term.ReadPassword(fd)
			return string(b), err
		},
	}
}

var errNotTerminal = errors.New("a entrada não é um terminal")

const usage = `selapay: a linha de comando da plataforma de pagamentos.

Uso:
  selapay listen --forward-to <endereço> [--events tipo1,tipo2] [--since latest|earliest] [--api-url URL] [--live]
      Lê os eventos da aplicação da chave, sem URL pública, e os encaminha ao
      endereço local, assinados como o webhook de produção (segredo local).
  selapay login --key
      Guarda a chave de API (lida sem eco) para os próximos comandos.
  selapay version
      Mostra a versão e o commit.

A chave vem de SELAPAY_API_KEY ou do selapay login. Nunca a passe como argumento.
`

func (a *app) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "listen":
		return a.listen(ctx, args[1:])
	case "login":
		return a.login(args[1:])
	case "version", "--version", "-v":
		fmt.Fprintln(a.stdout, versionLine())
		return exitOK
	case "help", "--help", "-h":
		fmt.Fprint(a.stdout, usage)
		return exitOK
	}
	fmt.Fprintf(a.stderr, "selapay: comando desconhecido %q\n\n%s", args[0], usage)
	return exitUsage
}

func (a *app) fail(format string, v ...any) int {
	fmt.Fprintf(a.stderr, "selapay: "+format+"\n", v...)
	return exitError
}

func keyEnvironment(key string) (string, bool) {
	switch {
	case strings.HasPrefix(key, "sk_live_"):
		return "live", true
	case strings.HasPrefix(key, "sk_test_"):
		return "test", true
	}
	return "", false
}
