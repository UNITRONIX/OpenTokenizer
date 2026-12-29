.PHONY: build build-plugins test run tidy docker docker-run clean

BINARY := openetokenizer
CONFIG := configs/openetokenizer.example.yaml

build:
	go build -o bin/$(BINARY) ./cmd/openetokenizer

build-plugins:
	go build -o bin/ot-payment-stripe ./cmd/ot-payment-stripe
	go build -o bin/ot-payment-p24 ./cmd/ot-payment-p24

test:
	go test ./...

run:
	go run ./cmd/openetokenizer serve --config $(CONFIG)

tidy:
	go mod tidy

docker:
	docker build -t openetokenizer:dev .

docker-run:
	docker compose up --build

clean:
	rm -rf bin openetokenizer.db openetokenizer.db-*
