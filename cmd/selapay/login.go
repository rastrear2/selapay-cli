package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// login guarda a chave de API, lida sem eco (ou de uma linha da entrada,
// quando ela não é um terminal). A chave nunca vai como argumento.
func (a *app) login(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	key := fs.Bool("key", false, "lê a chave de API sem eco e a guarda")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if !*key || fs.NArg() > 0 {
		fmt.Fprintln(a.stderr, "uso: selapay login --key (a chave é pedida sem eco; nunca a passe como argumento)")
		return exitUsage
	}
	fmt.Fprint(a.stderr, "Chave de API (sk_test_... ou sk_live_...): ")
	value, err := a.readSecret()
	if errors.Is(err, errNotTerminal) {
		line, rerr := bufio.NewReader(a.stdin).ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return a.fail("não foi possível ler a chave")
		}
		value, err = line, nil
	}
	fmt.Fprintln(a.stderr)
	if err != nil {
		return a.fail("não foi possível ler a chave")
	}
	value = strings.TrimSpace(value)
	if _, ok := keyEnvironment(value); !ok {
		return a.fail("isto não parece uma chave de API (começa com sk_test_ ou sk_live_)")
	}
	c, p, err := a.loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	c.APIKey = value
	if err := saveConfig(p, c); err != nil {
		return a.fail("não foi possível gravar a configuração: %v", err)
	}
	fmt.Fprintf(a.stdout, "Chave guardada em %s (permissão 0600).\n", p)
	return exitOK
}
