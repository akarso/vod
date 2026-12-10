.PHONY: build test lint vet vendor-check check sqlc
build:
	go build -mod=vendor -o bin/vod ./cmd/vod
test:
	go test ./...
vet:
	go vet ./...
lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.5.0 run
vendor-check:
	scripts/verify-vendor.test.sh && scripts/verify-vendor.sh
check: vet lint test build vendor-check
	./bin/vod theme:check
sqlc:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate
