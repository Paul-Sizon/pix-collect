// Package cli wires the kit for the commands: mock or live client, file
// layout under the output folder, and terminal styling.
package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/deliver"
	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/kit"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

// Paths is where the commands read and write, all under one folder.
type Paths struct{ Dir string }

func (p Paths) State() string      { return filepath.Join(p.Dir, "state.json") }
func (p Paths) MockAPI() string    { return filepath.Join(p.Dir, "mock-api.json") }
func (p Paths) Events() string     { return filepath.Join(p.Dir, "events.jsonl") }
func (p Paths) Deliveries() string { return filepath.Join(p.Dir, "deliveries") }
func (p Paths) Reconciled() string { return filepath.Join(p.Dir, "invoices.reconciled.csv") }
func (p Paths) Ledger() string     { return filepath.Join(p.Dir, "ledger.by-entity.csv") }

type Options struct {
	Out      string
	Live     bool
	Fixtures string
	Company  string
}

type Setup struct {
	Kit   *kit.Kit
	Mock  *jeeves.Mock // nil in live mode
	Paths Paths
}

// Build returns a kit ready to run. Mock mode (the default) needs nothing;
// live mode reads JEEVES_BASE_URL, JEEVES_ACCESS_TOKEN, JEEVES_CERT_FILE and
// JEEVES_KEY_FILE.
func Build(o Options) (*Setup, error) {
	p := Paths{Dir: o.Out}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, err
	}
	st, err := store.Open(p.State())
	if err != nil {
		return nil, err
	}
	bus := events.NewBus()
	if err := bus.WriteTo(p.Events()); err != nil {
		return nil, err
	}

	s := &Setup{Paths: p}
	var client jeeves.Client
	if o.Live {
		c, err := jeeves.NewHTTPClient(jeeves.HTTPConfig{
			BaseURL:  os.Getenv("JEEVES_BASE_URL"),
			Token:    os.Getenv("JEEVES_ACCESS_TOKEN"),
			CertFile: os.Getenv("JEEVES_CERT_FILE"),
			KeyFile:  os.Getenv("JEEVES_KEY_FILE"),
		})
		if err != nil {
			return nil, err
		}
		client = c
	} else {
		var scripts map[string]jeeves.Script
		if o.Fixtures != "" {
			if scripts, err = jeeves.LoadScripts(o.Fixtures); err != nil {
				return nil, err
			}
		}
		m := jeeves.NewMock(scripts)
		if err := m.PersistTo(p.MockAPI()); err != nil {
			return nil, err
		}
		s.Mock, client = m, m
	}

	s.Kit = &kit.Kit{
		Client:      client,
		Store:       st,
		Bus:         bus,
		Deliver:     deliver.Mock{Dir: p.Deliveries(), Company: o.Company},
		MaxAttempts: 4,
		Backoff:     500 * time.Millisecond,
	}
	return s, nil
}

// Terminal styling. Off when NO_COLOR is set or stdout isn't a terminal.

var color = func() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}()

func paint(code, s string) string {
	if !color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func Bold(s string) string   { return paint("1", s) }
func Dim(s string) string    { return paint("2", s) }
func Green(s string) string  { return paint("32", s) }
func Yellow(s string) string { return paint("33", s) }
func Red(s string) string    { return paint("31", s) }
func Cyan(s string) string   { return paint("36", s) }

// Status renders a charge status with a consistent color.
func Status(s jeeves.Status) string {
	label := fmt.Sprintf("%-12s", s)
	switch s {
	case jeeves.StatusPaid:
		return Green(label)
	case jeeves.StatusUnderReview:
		return Yellow(label)
	case jeeves.StatusExpired, jeeves.StatusCanceled:
		return Red(label)
	}
	return Cyan(label)
}

// Result renders a reconcile result.
func Result(r string) string {
	label := fmt.Sprintf("%-15s", r)
	switch r {
	case "matched":
		return Green(label)
	case "amount_mismatch", "expired", "canceled":
		return Red(label)
	case "under_review":
		return Yellow(label)
	}
	return Dim(label)
}

// Section prints a step heading.
func Section(n int, title string) {
	fmt.Printf("\n%s %s\n", Bold(Cyan(fmt.Sprintf("%d", n))), Bold(title))
}

// Note prints an indented aside.
func Note(format string, a ...any) {
	fmt.Println(Dim("  " + fmt.Sprintf(format, a...)))
}

// Pad right-pads s to n visible characters (s must not contain color codes).
func Pad(s string, n int) string {
	if r := n - len([]rune(s)); r > 0 {
		return s + strings.Repeat(" ", r)
	}
	return s
}

// Fatal prints and exits.
func Fatal(err error) {
	fmt.Fprintln(os.Stderr, Red("error: ")+err.Error())
	os.Exit(1)
}
