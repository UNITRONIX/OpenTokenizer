FROM golang:1.26.12 AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/openetokenizer ./cmd/openetokenizer

# Static distroless image; the database lives in an external PostgreSQL service
# (see docker-compose.yml). Mount the config read-only and restrict exposure.
FROM gcr.io/distroless/static-debian12

COPY --from=build /out/openetokenizer /usr/local/bin/openetokenizer
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/openetokenizer"]
CMD ["serve", "--config", "/etc/openetokenizer/config.yaml"]
