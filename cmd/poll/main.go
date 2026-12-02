// Command poll follows every open charge until it is paid, canceled or
// expired, emits one kit event per status change, and writes the
// reconciled CSV for the ERP.
//
//	go run ./cmd/poll
//	go run ./cmd/poll -hook http://localhost:8081/hooks   # with cmd/receiver
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/cli"
	"github.com/Paul-Sizon/pix-collect/internal/kit"
)

func main() {
	out := flag.String("out", "out", "output folder written by collect")
	live := flag.Bool("live", false, "call the real API")
	fixtures := flag.String("fixtures", "testdata/fixtures/scenarios.json", "mock timelines (mock mode only)")
	interval := flag.Duration("interval", 0, "time between rounds (default 15s live, 400ms mock)")
	batch := flag.Bool("batch", false, "one list call per 500 open charges instead of one GET each")
	once := flag.Bool("once", false, "poll a single round and exit")
	hook := flag.String("hook", "", "also POST signed events to this URL")
	flag.Parse()

	if *interval == 0 {
		*interval = 400 * time.Millisecond
		if *live {
			*interval = 15 * time.Second // a kit choice: the docs give no interval or rate limit
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	s, err := cli.Build(cli.Options{Out: *out, Live: *live, Fixtures: *fixtures})
	if err != nil {
		cli.Fatal(err)
	}
	if *hook != "" {
		secret := os.Getenv("PIXCOLLECT_HOOK_SECRET")
		if secret == "" {
			secret = "dev-secret"
			cli.Note("PIXCOLLECT_HOOK_SECRET not set, signing with %q", secret)
		}
		s.Kit.Bus.PostTo(*hook, secret)
	}

	sub, unsub := s.Kit.Bus.Subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range sub {
			cli.PrintEvent(e)
		}
	}()

	fmt.Printf("%s every %s %s\n", cli.Bold("Polling open charges"), interval, cli.Dim("(Jeeves has no Pix paid webhook yet)"))
	pollCtx, cancel := context.WithCancel(ctx)
	quiet := 0
	_ = s.Kit.Poll(pollCtx, *interval, *batch, func(st kit.PollStats) {
		for _, err := range st.Errors {
			cli.Note("will retry: %v", err)
		}
		if st.Changed == 0 {
			quiet++
		} else {
			quiet = 0
		}
		// In mock mode a charge with no script never moves; stop instead of
		// spinning forever. Live mode keeps going until Ctrl-C.
		if *once || (s.Mock != nil && quiet >= 3) {
			cancel()
		}
	})
	cancel()
	time.Sleep(50 * time.Millisecond) // let async publishes land
	unsub()
	<-done
	if err := s.Kit.Bus.Close(); err != nil {
		cli.Fatal(fmt.Errorf("close event log: %w", err))
	}

	rows, err := cli.WriteOutputs(s.Paths, s.Kit.Store.All())
	if err != nil {
		cli.Fatal(err)
	}
	fmt.Println()
	cli.PrintRows(rows)
	open := 0
	for _, r := range rows {
		if r.Result == "still_open" || r.Result == "under_review" {
			open++
		}
	}
	fmt.Printf("\n%s %s\n", cli.Green("✓"), "wrote "+s.Paths.Reconciled()+" and "+s.Paths.Ledger())
	if open > 0 {
		cli.Note("%d charge(s) still open. Run poll again later, or reissue: go run ./cmd/collect -reissue INV-… -amount …", open)
	}
}
