# Same checks CI runs. TEST_DATABASE_URL must point at an empty, disposable database.
TEST_DATABASE_URL ?= postgres://hookline:hookline@localhost:5432/hookline_test?sslmode=disable

.PHONY: check fmt lint test test-integration cover build run

check: fmt lint test test-integration ## everything CI checks except the vulnerability scan

fmt:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "run gofmt -w ." && exit 1)

lint:
	go vet ./...
	golangci-lint run ./...

test: ## unit tests, no database needed
	go test -race ./...

test-integration: ## unit + integration tests against Postgres, with the coverage floor
	HOOKLINE_TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -race -count=1 \
		-coverpkg=./internal/... -coverprofile=coverage.out ./...
	scripts/coverage-check.sh coverage.out 80

build:
	CGO_ENABLED=0 go build -trimpath -o bin/hookline ./cmd/hookline

run: build
	bin/hookline serve
