FROM golang:1.26 AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/openetokenizer ./cmd/openetokenizer

# Runs as root inside the container so the /data volume is writable without
# extra init steps; mount the config read-only and restrict port exposure.
FROM gcr.io/distroless/static-debian12

COPY --from=build /out/openetokenizer /usr/local/bin/openetokenizer
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/openetokenizer"]
CMD ["serve", "--config", "/etc/openetokenizer/config.yaml"]
