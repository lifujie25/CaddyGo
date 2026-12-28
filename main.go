package main

import (
	_ "embed"
	"log"
	"strings"

	"github.com/lifujie25/CaddyGo/internal/caddygo"
)

//go:embed VERSION
var version string

func main() {
	if err := caddygo.Run(strings.TrimSpace(version)); err != nil {
		log.Fatal(err)
	}
}
