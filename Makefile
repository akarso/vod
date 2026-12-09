.PHONY: build test lint check
build:
	go build -mod=vendor -o bin/vod ./cmd/vod
test:
	go test ./...
lint:
	golangci-lint run
check: lint test build

sqlc:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate
