# Dashboard image: go run ./cmd/web, built static, on distroless.
FROM golang:1.25 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/web ./cmd/web

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/web /app/web
COPY testdata/invoices.csv testdata/invoices.csv
COPY testdata/fixtures/scenarios.json testdata/fixtures/scenarios.json
EXPOSE 8080
# The kit posts webhooks to its own receiver on this address.
ENTRYPOINT ["/app/web", "-addr", "0.0.0.0:8080", "-out", "/tmp/web"]
