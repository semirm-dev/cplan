// cplan asks a few questions about a Kubernetes platform (cloud, envs, HA, load,
// database, public entrypoint) in the browser and hands back the address plan,
// Terraform, manifests and step-by-step instructions as a zip.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"cplan/web"
)

func main() {
	addr := flag.String("addr", "localhost:8080", "where the web page listens")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := web.Serve(ctx, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "cplan: "+err.Error())
		os.Exit(1)
	}
}
