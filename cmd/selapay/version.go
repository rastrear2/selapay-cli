package main

import (
	"fmt"
	"runtime"
	"runtime/debug"

	selapay "github.com/rastrear2/selapay-sdk-go"
)

// Preenchidos no release por -ldflags "-X main.version=... -X main.commit=...".
var (
	version = ""
	commit  = ""
)

// buildVersion devolve a versão e o commit: os do release ou, sem eles, os
// que o Go gravou no binário.
func buildVersion() (string, string) {
	v, c := version, commit
	if info, ok := debug.ReadBuildInfo(); ok {
		if v == "" && info.Main.Version != "" && info.Main.Version != "(devel)" {
			v = info.Main.Version
		}
		for _, s := range info.Settings {
			if c == "" && s.Key == "vcs.revision" {
				c = s.Value
			}
		}
	}
	if v == "" {
		v = "dev"
	}
	if c == "" {
		c = "desconhecido"
	} else if len(c) > 12 {
		c = c[:12]
	}
	return v, c
}

func versionLine() string {
	v, c := buildVersion()
	return fmt.Sprintf("selapay %s (commit %s, %s/%s, SDK Go %s)", v, c, runtime.GOOS, runtime.GOARCH, selapay.Version)
}

func userAgent() string {
	v, _ := buildVersion()
	return "selapay-cli/" + v
}
