// cplan asks a few questions about a Kubernetes platform (cloud, envs, HA, load,
// database, public entrypoint) and writes the address plan, Terraform, manifests
// and step-by-step instructions to a directory, in the terminal or the browser.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"cplan/flow"
	"cplan/tui"
	"cplan/web"
)

func main() {
	out := flag.String("out", "infra", "directory to write into; must be missing or empty")
	useWeb := flag.Bool("web", false, "ask in the browser instead of the terminal")
	addr := flag.String("addr", "localhost:8080", "where -web listens")
	flag.Parse()

	if err := run(*out, *useWeb, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "cplan: "+err.Error())
		os.Exit(1)
	}
}

func run(out string, useWeb bool, addr string) error {
	if err := flow.CheckEmpty(out); err != nil {
		return err
	}
	if !useWeb {
		return tui.Run(out)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return web.Serve(ctx, addr, out)
}
