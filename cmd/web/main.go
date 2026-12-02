// Command web serves the live dashboard on the mock API.
//
//	go run ./cmd/web            # http://localhost:8080
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/cli"
	"github.com/Paul-Sizon/pix-collect/internal/web"
)

func main() {
	addr := flag.String("addr", "localhost:8080", "listen address")
	sample := flag.String("sample", "testdata/invoices.csv", "sample invoice CSV")
	fixtures := flag.String("fixtures", "testdata/fixtures/scenarios.json", "mock timelines")
	out := flag.String("out", "out/web", "where delivery files and events are written")
	interval := flag.Duration("interval", 1400*time.Millisecond, "poll interval")
	flag.Parse()

	secret := os.Getenv("PIXCOLLECT_HOOK_SECRET")
	if secret == "" {
		secret = "dev-secret"
	}
	srv, err := web.New(web.Config{
		Addr: *addr, SampleCSV: *sample, Fixtures: *fixtures, OutDir: *out,
		HookSecret: secret, Interval: *interval,
	})
	if err != nil {
		cli.Fatal(err)
	}
	fmt.Printf("%s http://%s %s\n", cli.Bold("pix-collect dashboard on"), *addr, cli.Dim("(mock API, sample data)"))
	if err := cli.Serve(*addr, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}
