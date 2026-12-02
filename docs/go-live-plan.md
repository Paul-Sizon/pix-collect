# Go-live plan: invoice-to-Pix for a new Brazil AR customer

One page. What I'd bring to the first call, what has to be true before real money moves, and what could go wrong.

## 1. Scoping call (week 1)

- **Source of invoices.** Which ERP (NetSuite, Omie, Conta Azul, TOTVS, SAP)? Can it export unpaid invoices on a schedule, and in what format? Who owns that export?
- **Volume and timing.** Invoices per day and peak days. Same-day due dates? This sets the poll interval and whether to use the list endpoint.
- **Payers.** Mix of companies (CNPJ) and people (CPF). Do we have a phone or email for each? Who is allowed to send them messages, and from which number or domain?
- **Due dates.** Their payment terms, mapped to `dueDate` and `daysPayableAfterDue` (0 to 180).
- **Changes after issue.** How often amounts change after an invoice goes out. Each change is a cancel and reissue, so the payer gets a new code.
- **Entities.** One CNPJ or several? Which Jeeves BRL account each one collects into.
- **What "done" means to finance.** Which file they import, which column they match on, and who reviews flagged rows.

## 2. Build and test (weeks 1–2)

- Map their export to the input columns. Keep the mapping in config, not code.
- Run the sample flow in the sandbox: create, 409 on rerun, cancel, list by `externalId`.
- Ask Jeeves support how to make a sandbox charge `paid`, `under_review` and `expired`, so every reconcile path gets tested.
- Agree the message text with the customer, in Portuguese, from their sender.
- Load test the poller against their peak day.

## 3. Go-live checklist

- [ ] Production credentials and mTLS certificate issued, stored in a secret manager, rotation owner named
- [ ] Pix key active on the account (otherwise create returns `422`)
- [ ] Invoice export runs on schedule and lands where the kit reads it
- [ ] State store backed up, or on durable storage
- [ ] Poll interval agreed and logged (the docs give no rate limit for this API)
- [ ] Reconciled file imported once into a test ledger and checked by finance
- [ ] Alerting on: create failures, `422`, charges stuck in `under_review`, poller not running
- [ ] Runbook: how to reissue, how to rerun safely, who to call at Jeeves
- [ ] First week: daily review of flagged rows with the customer's finance team

## 4. Risks

| Risk | Impact | Mitigation |
|---|---|---|
| No paid webhook | Payment confirmation lags by one poll interval | Tune the interval. Switch to webhooks when Jeeves ships them; kit events keep the customer's integration unchanged. |
| Payer pays after expiry | Money with no open charge | Not described in the docs. Record whatever the API reports and never drop it. Ask Jeeves before go-live. |
| Amount changes after the message went out | Payer pays a canceled code | Cancel first, then reissue and re-send with a clear "this replaces" message. |
| Duplicate invoices in the export | Double charge | Rejected in the file and blocked by `externalId` at the API. |
| `under_review` lasts days | Finance sees "paid" in the bank but not in the file | Export it as `under_review`, never as paid. Escalate after an agreed time. |
| One invoice split across two entities | Wrong account collects it | Split before export, one charge per entity. Flag it in scoping. |
| Lost local state | Re-sent messages | The 409 path prevents double charges. Re-sending the same code is harmless but should be rare: keep state durable. |

## 5. Open questions for Jeeves

- Does a canceled or expired charge free its `externalId`? (The kit assumes not and versions it: `-v2`.)
- Recommended poll interval and rate limits for Pix charges.
- What happens to a payment made after `payableUntil`, or during the 1 to 3 days before `expired` is set?
- Is a Pix paid webhook on the roadmap, and will it be signed like the card webhooks?
