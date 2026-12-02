// Command collect reads an invoice export, creates one Pix charge per valid
// row and hands each charge to the payer. Safe to rerun.
//
//	go run ./cmd/collect -in testdata/invoices.csv
//	go run ./cmd/collect -reissue INV-2046 -amount 590.00
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/cli"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

func main() {
	in := flag.String("in", "testdata/invoices.csv", "unpaid-invoice CSV")
	out := flag.String("out", "out", "output folder (state, deliveries, events)")
	live := flag.Bool("live", false, "call the real API (needs JEEVES_ACCESS_TOKEN and mTLS cert)")
	fixtures := flag.String("fixtures", "testdata/fixtures/scenarios.json", "mock timelines (mock mode only)")
	company := flag.String("company", "Your Company", "sender name in payer messages")
	reissue := flag.String("reissue", "", "invoice number to cancel and reissue")
	amount := flag.String("amount", "", "new amount for -reissue, e.g. 590.00")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	s, err := cli.Build(cli.Options{Out: *out, Live: *live, Fixtures: *fixtures, Company: *company})
	if err != nil {
		cli.Fatal(err)
	}
	defer func() { _ = s.Kit.Bus.Close() }()

	if *reissue != "" {
		var amt money.BRL
		if *amount != "" {
			if amt, err = money.Parse(*amount); err != nil {
				cli.Fatal(err)
			}
		}
		o, err := s.Kit.Reissue(ctx, *reissue, amt)
		if err != nil {
			cli.Fatal(err)
		}
		rec, _ := s.Kit.Store.Get(*reissue)
		fmt.Printf("%s %s canceled and reissued as %s for %s\n", cli.Green("✓"), *reissue, cli.Bold(rec.ExternalID), o.Charge.Amount.Display())
		cli.PrintOutcome(o)
		return
	}

	f, err := os.Open(*in)
	if err != nil {
		cli.Fatal(err)
	}
	res, err := invoice.Parse(f, jeeves.Today(time.Now()))
	_ = f.Close() // read-only
	if err != nil {
		cli.Fatal(err)
	}

	fmt.Printf("%s %d valid, %d rejected\n", cli.Bold(*in), len(res.Valid), len(res.Rejected))
	cli.PrintRejected(res.Rejected)
	fmt.Println()
	failed := 0
	for _, o := range s.Kit.Collect(ctx, res.Valid) {
		cli.PrintOutcome(o)
		if o.Err != nil {
			failed++
		}
	}
	fmt.Printf("\n%s next: go run ./cmd/poll\n", cli.Dim("state saved to "+s.Paths.State()+"."))
	if failed > 0 {
		_ = s.Kit.Bus.Close() // flush the event log before exiting non-zero
		os.Exit(1)            //nolint:gocritic // exitAfterDefer: closed by hand on the line above
	}
}
