// Command demo runs the whole story in one go, against the mock API:
// invoices in, charges out, a lost-state rerun, polling, a reissue, and the
// reconciled file back for the ERP.
//
//	go run ./cmd/demo          # paced for reading
//	go run ./cmd/demo -fast    # no pauses
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/cli"
	"github.com/Paul-Sizon/pix-collect/internal/deliver"
	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/kit"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/reconcile"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

func main() {
	in := flag.String("in", "testdata/invoices.csv", "unpaid-invoice CSV")
	fixtures := flag.String("fixtures", "testdata/fixtures/scenarios.json", "mock timelines")
	outDir := flag.String("out", "out/demo", "output folder (wiped on each run)")
	fast := flag.Bool("fast", false, "skip the pauses")
	flag.Parse()

	pause := func(d time.Duration) {
		if !*fast {
			time.Sleep(d)
		}
	}
	ctx := context.Background()

	if err := os.RemoveAll(*outDir); err != nil {
		cli.Fatal(err)
	}
	p := cli.Paths{Dir: *outDir}
	scripts, err := jeeves.LoadScripts(*fixtures)
	if err != nil {
		cli.Fatal(err)
	}
	api := jeeves.NewMock(scripts)
	bus := events.NewBus()
	if err := bus.WriteTo(p.Events()); err != nil {
		cli.Fatal(err)
	}
	newKit := func(st *store.Store) *kit.Kit {
		return &kit.Kit{
			Client: api, Store: st, Bus: bus,
			Deliver:     deliver.Mock{Dir: p.Deliveries(), Company: "Your Company"},
			MaxAttempts: 4, Backoff: 200 * time.Millisecond,
		}
	}
	st, _ := store.Open(p.State())
	k := newKit(st)

	fmt.Println(cli.Bold("pix-collect") + cli.Dim(" · invoice export → Pix charges → reconciled ERP file"))
	fmt.Println(cli.Dim("Unofficial demo built from Jeeves's public API docs. Mock API, sample data, nothing is sent."))
	pause(900 * time.Millisecond)

	// 1. Read the export.
	cli.Section(1, "Read the unpaid-invoice export")
	f, err := os.Open(*in)
	if err != nil {
		cli.Fatal(err)
	}
	res, err := invoice.Parse(f, jeeves.Today(time.Now()))
	_ = f.Close() // read-only
	if err != nil {
		cli.Fatal(err)
	}
	cli.Note("%s: %d rows valid, %d stopped before reaching the API", *in, len(res.Valid), len(res.Rejected))
	cli.PrintRejected(res.Rejected)
	pause(1200 * time.Millisecond)

	// 2. Create and deliver.
	cli.Section(2, "Create one Pix charge per invoice, then hand it to the payer")
	cli.Note("POST /v1/pix-charges with externalId = invoice number. Jeeves doesn't deliver charges, so the kit does.")
	for _, o := range k.Collect(ctx, res.Valid) {
		cli.PrintOutcome(o)
		pause(250 * time.Millisecond)
	}
	pause(900 * time.Millisecond)

	// 3. Lose local state, rerun.
	cli.Section(3, "Crash before the state file was saved? Run it again")
	cli.Note("Fresh local state, same file. The externalId makes the API answer 409 with the existing charge.")
	fresh, _ := store.Open(filepath.Join(*outDir, "state.lost.json"))
	for _, o := range newKit(fresh).Collect(ctx, res.Valid[:3]) {
		cli.PrintOutcome(o)
		pause(250 * time.Millisecond)
	}
	cli.Note("… same for the rest. Worst case the payer gets the same code twice, never a second charge.")
	pause(1200 * time.Millisecond)

	// 4. Poll.
	cli.Section(4, "Follow each charge until it's final")
	cli.Note("No Pix paid webhook yet, so poll. under_review isn't final: it can go back to active.")
	sub, unsub := bus.Subscribe()
	feed := make(chan struct{})
	go func() {
		defer close(feed)
		for e := range sub {
			cli.PrintEvent(e)
		}
	}()
	poll := func() {
		quiet := 0
		pctx, cancel := context.WithCancel(ctx)
		defer cancel()
		_ = k.Poll(pctx, 350*time.Millisecond, true, func(s kit.PollStats) {
			if s.Changed == 0 {
				quiet++
			} else {
				quiet = 0
			}
			if quiet >= 2 {
				cancel()
			}
		})
	}
	if *fast {
		for range 6 {
			k.PollOnce(ctx, true)
		}
	} else {
		poll()
	}
	pause(600 * time.Millisecond)

	// 5. Reissue.
	cli.Section(5, "The customer changes an amount")
	cli.Note("INV-2046 is still open and the price dropped to R$ 590,00. A Pix charge can't be edited: cancel, then reissue.")
	o, err := k.Reissue(ctx, "INV-2046", money.BRL(59000))
	if err != nil {
		cli.Fatal(err)
	}
	rec, _ := k.Store.Get("INV-2046")
	fmt.Printf("  %s INV-2046   canceled %s, reissued as %s for %s\n", cli.Green("✓"), cli.Dim(rec.Superseded[0][:8]+"…"), cli.Bold(rec.ExternalID), o.Charge.Amount.Display())
	pause(500 * time.Millisecond)
	if *fast {
		for range 3 {
			k.PollOnce(ctx, false)
		}
	} else {
		poll()
	}
	time.Sleep(30 * time.Millisecond)
	unsub()
	<-feed

	// 6. Hand back.
	cli.Section(6, "Hand a reconciled file back to the ERP")
	rows, err := cli.WriteOutputs(p, k.Store.All())
	if err != nil {
		cli.Fatal(err)
	}
	cli.PrintRows(rows)
	var collected money.BRL
	flagged := 0
	for _, r := range rows {
		if r.PaidAmount != nil {
			collected += *r.PaidAmount
		}
		if r.Result != reconcile.Matched {
			flagged++
		}
	}
	fmt.Printf("\n  %s collected, %d of %d invoices need a human (flagged above)\n", cli.Bold(collected.Display()), flagged, len(rows))
	if err := bus.Close(); err != nil {
		cli.Fatal(fmt.Errorf("close event log: %w", err))
	}

	fmt.Println()
	fmt.Println(cli.Bold("Files"))
	for _, f := range []string{p.Reconciled(), p.Ledger(), p.Events(), p.Deliveries() + "/INV-2042/whatsapp.txt", p.Deliveries() + "/INV-2042/qr.jpg"} {
		fmt.Println("  " + f)
	}
	fmt.Printf("\n%s %s\n", cli.Bold("Watch it live:"), "go run ./cmd/web  →  http://localhost:8080")
}
