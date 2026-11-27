.PHONY: test test-race test-cover test-arch test-integration lint build build-guest check-docs install-hooks clean ci

test:
	go test ./...

test-race:
	go test -race ./...

test-cover:
	go test -race -coverprofile=coverage.out ./... && go tool cover -func=coverage.out

test-arch:
	go test -v -run 'TestArchitectureDependencies|TestCheckImportRuleNegative' ./internal

test-integration:
	go test -race -tags=integration ./test/gates/...

lint:
	go vet ./...

build:
	mkdir -p bin && go build -o bin/beetle ./cmd/beetle

build-guest:
	mkdir -p bin && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/beetle-guest-linux-arm64 ./cmd/beetle-guest

check-docs:
	python3 scripts/check_docs.py

install-hooks:
	chmod +x .githooks/commit-msg .githooks/pre-commit && git config core.hooksPath .githooks

clean:
	rm -rf bin dist coverage.out

ci: lint test-arch test-race build build-guest
