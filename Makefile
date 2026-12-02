# Everything a reviewer needs; no CI on purpose (see README).

FUZZTIME ?= 20s

.PHONY: check test race cover lint vuln fuzz demo web

check: lint race ## lint and the full test suite under the race detector

test:
	go test ./...

race:
	go test -race -count=1 ./...

cover:
	go test -coverprofile=out/cover.out ./internal/... && go tool cover -func=out/cover.out | tail -1

lint:
	golangci-lint run ./...

vuln:
	govulncheck ./...

fuzz: ## each fuzz target for FUZZTIME
	go test ./internal/money   -run '^$$' -fuzz '^FuzzParse$$'  -fuzztime $(FUZZTIME)
	go test ./internal/brcode  -run '^$$' -fuzz '^FuzzEncode$$' -fuzztime $(FUZZTIME)
	go test ./internal/invoice -run '^$$' -fuzz '^FuzzParse$$'  -fuzztime $(FUZZTIME)
	go test ./internal/events  -run '^$$' -fuzz '^FuzzVerify$$' -fuzztime $(FUZZTIME)

demo:
	go run ./cmd/demo

web:
	go run ./cmd/web
