// terraform-provider-ohapi manages ohapi projects, environments and secrets.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/provider"
)

// version is set at release time: -ldflags "-X main.version=…".
var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run the provider with support for debuggers")
	flag.Parse()

	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.terraform.io/obsidian-heron/ohapi",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err.Error())
	}
}
