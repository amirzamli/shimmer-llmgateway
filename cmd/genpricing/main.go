// Command genpricing regenerates internal/pricing/models.json from models.dev.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/amirzamli/shimmer-llmgateway/internal/pricing"
)

func main() {
	out := flag.String("out", pricing.DefaultPath, "output path for the generated models.json")
	src := flag.String("source", pricing.SourceURL, "source catalog URL")
	timeout := flag.Duration("timeout", 60*time.Second, "source fetch timeout")
	flag.Parse()

	ft, err := pricing.FetchAndBuild(*src, *timeout)
	if err == nil {
		err = pricing.WriteSnapshot(*out, ft)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "genpricing: %v\n", err)
		os.Exit(1)
	}
	n := 0
	for _, p := range ft.Providers {
		n += len(p.Models)
	}
	fmt.Printf("genpricing: wrote %s (%d providers, %d models, fetched %s)\n", *out, len(ft.Providers), n, ft.FetchedAt)
}
