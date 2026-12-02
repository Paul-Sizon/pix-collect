// Command receiver is a stand-in for the customer's system: it accepts the
// kit's signed events, verifies the HMAC, and prints them. Run it next to
// `poll -hook http://localhost:8081/hooks`.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/cli"
	"github.com/Paul-Sizon/pix-collect/internal/events"
)

func main() {
	addr := flag.String("addr", "localhost:8081", "listen address")
	flag.Parse()
	secret := os.Getenv("PIXCOLLECT_HOOK_SECRET")
	if secret == "" {
		secret = "dev-secret"
	}

	var mu sync.Mutex
	seen := map[string]bool{} // Idempotency-Key: retried deliveries are acknowledged once

	mux := http.NewServeMux()
	mux.HandleFunc("POST /hooks", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		if err := events.Verify([]byte(secret), r.Header.Get(events.SignatureHeader), body, time.Now(), 5*time.Minute); err != nil {
			fmt.Println(cli.Red("✗ rejected: ") + err.Error())
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		var e events.Event
		if err := json.Unmarshal(body, &e); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		dup := seen[e.ID]
		seen[e.ID] = true
		mu.Unlock()
		if dup {
			w.WriteHeader(http.StatusOK)
			return
		}
		fmt.Print(cli.Green("✓ verified "))
		cli.PrintEvent(e)
		if e.Type == events.ChargeCreated || e.Type == events.ChargeDelivered {
			fmt.Printf("  %s %s\n", cli.Dim(e.InvoiceNumber), cli.Dim(e.Type))
		}
		w.WriteHeader(http.StatusNoContent)
	})

	fmt.Printf("%s on http://%s/hooks %s\n", cli.Bold("Listening for kit events"), *addr, cli.Dim("(secret from PIXCOLLECT_HOOK_SECRET)"))
	if err := cli.Serve(*addr, mux); err != nil {
		log.Fatal(err)
	}
}
