// Command web serves the live dashboard on the mock API.
//
//	go run ./cmd/web            # http://localhost:8080
//
// Every visitor gets an isolated session (signed cookie), so one instance
// can be shared publicly.
package main

import (
	"crypto/rand"
	"encoding/hex"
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
	ttl := flag.Duration("session-ttl", 30*time.Minute, "drop a visitor's session after this much inactivity")
	maxSessions := flag.Int("max-sessions", 200, "most visitor sessions kept at once")
	flag.Parse()

	secret := os.Getenv("PIXCOLLECT_HOOK_SECRET")
	if secret == "" {
		// The kit and the receiver live in this process, so a random secret
		// per run works and nobody can sign events with a known default.
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			cli.Fatal(err)
		}
		secret = hex.EncodeToString(b)
	}
	srv, err := web.New(web.Config{
		Addr: *addr, SampleCSV: *sample, Fixtures: *fixtures, OutDir: *out,
		HookSecret: secret, Interval: *interval,
		SessionTTL: *ttl, MaxSessions: *maxSessions,
	})
	if err != nil {
		cli.Fatal(err)
	}
	fmt.Printf("%s http://%s %s\n", cli.Bold("pix-collect dashboard on"), *addr, cli.Dim("(mock API, sample data)"))
	err = cli.Serve(*addr, srv.Handler())
	srv.Close() // stop every session and delete its files
	if err != nil {
		log.Fatal(err)
	}
}
