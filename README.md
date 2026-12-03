# pix-collect

Turn an unpaid-invoice export into Pix charges, follow each charge until it's paid, and give finance a reconciled file to import into their ERP.

> **Unofficial.** Built from the public [Jeeves Pix Charges docs](https://tryjeeves.redocly.app/receivables/issuing-pix-charges) as a demo. Not a Jeeves product. Runs against a built-in mock by default, so no account is needed. The mock follows the documented Pix Charges endpoints, statuses and errors. The black-and-gold look nods to Jeeves; the lion mark is original, not their logo.

![Landing page](docs/landing.jpg)

![Dashboard](docs/dashboard.jpg)

## Why this exists

Jeeves launched accounts receivable in Brazil. Two things are left for the customer to handle:

- *"There are no webhooks for Pix charges yet. Poll the charge until it reaches a final status."*
- *"Jeeves does not deliver the charge. Share it through your own channel: email, WhatsApp or your app."*

And finance still needs the result back in their accounting system. This kit covers that last mile.

## Run it

Needs Go 1.25+.

```sh
go run ./cmd/web     # overview at http://localhost:8080, live demo at /#demo
go run ./cmd/demo    # the same story in the terminal, about 10 seconds
make check           # lint + every test under the race detector
```

In the dashboard: load the sample export and create the charges. Open any invoice to see the WhatsApp or email message the payer got, then play the payer and the bank. Try **Lose local state** (nothing gets charged twice) and **Send a forged event** (the receiver rejects it).

Each visitor gets their own isolated session (a signed cookie), so one hosted instance can be shared: people never see or reset each other's runs. Idle sessions are dropped after 30 minutes, and at most 200 are kept (`-session-ttl`, `-max-sessions`).

Step by step, the way you'd run it for a customer:

```sh
go run ./cmd/collect -in testdata/invoices.csv        # validate, create, deliver
go run ./cmd/poll                                     # follow until final, write the ERP file
go run ./cmd/collect -reissue INV-2046 -amount 590.00 # price changed: cancel and reissue
```

Output lands in `out/`: `invoices.reconciled.csv`, `ledger.by-entity.csv`, `events.jsonl`, and one folder per invoice with the message and `qr.jpg`.

## What it does

1. **Reads the export** and stops bad rows before they reach the API: CPF/CNPJ check digits, amounts with more than two decimals, due dates outside the allowed window, and duplicate invoice numbers.
2. **Creates one charge per invoice** with `POST /v1/pix-charges`. The invoice number is the `externalId`.
3. **Hands it to the payer** by WhatsApp for phone numbers, email otherwise. Mocked: written to disk, never sent.
4. **Polls until final** (`paid`, `canceled`, `expired`) and emits one signed kit event per status change. This stands in for the missing paid-webhook.
5. **Writes the reconciled file**: one row per invoice, with the bank's `endToEndId` for paid ones and a clear flag for everything else.

## How it stays safe

| Situation | What the kit does |
|---|---|
| Job reruns | Invoices already tracked locally are skipped, with no API call. |
| Local state lost mid-run | Same `externalId` → API answers `409` with `errorData.chargeId` → the kit continues with that charge. Nothing is charged twice. |
| `502` from the Pix provider | Retries the identical body, with backoff. |
| `under_review` | Not final. Keeps polling; it can go back to `active`. |
| Amount changes | Charges can't be edited. Cancel, then reissue as `INV-2046-v2`. Old `externalId`s are never reused. |
| Paid amount ≠ invoice | Flagged `amount_mismatch`. The docs say this can't happen; the check is cheap insurance. |
| Network error while polling | Retried next round. Never marks an invoice paid on a guess. |
| Poller restarts | The last seen status is saved, so no duplicate events. |

Kit events are signed with HMAC-SHA256 over `timestamp.body`, and old timestamps are rejected. `cmd/receiver` shows the customer side.

State, event log and payer messages hold CPF/CNPJ numbers and contact details (personal data under the LGPD), so the kit writes them owner-only (`0600`/`0700`). Amounts are integer centavos end to end; the parser rejects anything that isn't plain `123.45`.

## Files

**In:** `invoice_number, payer_name, person_type, document_number, amount_brl, due_date, days_payable_after_due, memo, notify_to, entity`

**Out:** `invoice_number, entity, charge_id, external_id, invoice_amount_brl, paid_amount_brl, status, reconcile_result, paid_at, end_to_end_id, payer_name, payer_bank, payable_until, notes`

These column names are a kit convention, not any ERP's official format. `reconcile_result` is one of `matched`, `amount_mismatch`, `expired`, `canceled`, `under_review`, `still_open`.

## Against the real sandbox

```sh
export JEEVES_ACCESS_TOKEN=…   # an already-issued OAuth client-credentials token (pix_charges:read, pix_charges:write); the kit doesn't fetch or refresh it
export JEEVES_CERT_FILE=… JEEVES_KEY_FILE=…   # mTLS certificate from Jeeves support
go run ./cmd/collect -live && go run ./cmd/poll -live
```

Same code path as the mock, behind one `Client` interface. Never commit credentials. I haven't run this against the sandbox: it needs an account.

## Not covered

Boletos, a live ERP connection (the CSV is the integration surface), real WhatsApp/email sending, and Jeeves's own webhooks (they cover card transactions only).

The go-live plan for a real customer is in [docs/go-live-plan.md](docs/go-live-plan.md): scoping questions, a checklist, and risks.

## Tests

```sh
make check   # golangci-lint (config in .golangci.yml) and go test -race ./...
make cover   # about 89% of statements in internal/
make fuzz    # money parsing, BR Code encoding, CSV parsing, signature checks
make vuln    # govulncheck
```

- **Whole flow:** a golden-file test runs the sample export through create, deliver, poll and reconcile, then compares the output with `testdata/invoices.reconciled.csv`. Regenerate it with `go test ./internal/kit -update`.
- **Dashboard:** tests drive the dashboard over real HTTP. They load a file, collect, lose local state (all 7 charges come back through 409), reissue, verify webhook signatures, and reset while a run is still going. Two browsers at once stay isolated, forged session cookies get a fresh session, and idle sessions expire and delete their files.
- **Bug fixes:** each bug fixed in review has a regression test that fails on the old code.

`govulncheck` reports issues in old Go standard libraries. Build with a current patch release of Go.

## Layout

```
cmd/        collect · poll · demo · web · receiver
internal/
  jeeves/     API types, HTTP client, mock
  invoice/    CSV parsing and validation
  kit/        create, deliver, reissue, poll
  reconcile/  ERP file and per-entity ledger
  events/     signed kit events
  brcode/     Pix copy-paste payload and QR
  web/        dashboard (static files embedded)
testdata/   sample export, mock timelines, golden output
```
