.PHONY: build test lint check
build:
	go build -mod=vendor -o bin/vod ./cmd/vod
test:
	go test ./...
lint:
	golangci-lint run
check: lint test build
