.PHONY: build test e2e stress lint vet vendor-check check sqlc
build:
	go build -mod=vendor -o bin/vod ./cmd/vod
test:
	go test ./...
vet:
	go vet -tags e2e,stress ./...
e2e:
	go test -count=1 -tags e2e ./e2e/
# Load tests (heavy, need >= 2 cores); not part of check.
stress:
	go test -count=3 -race -tags stress -run 'AFloodAtTheAdmin' ./internal/identity/app/
lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.5.0 run
vendor-check:
	scripts/verify-vendor.test.sh && scripts/verify-vendor.sh && scripts/verify-vendor.sh e2e/vendor && scripts/verify-vendor.sh themes/polonia/static/fonts
check: vet lint test e2e build vendor-check
	./bin/vod theme:check
	VOD_THEME_DIR=themes/polonia ./bin/vod theme:check
sqlc:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate
