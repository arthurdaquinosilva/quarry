BINARY  := quarry
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
FUZZTIME ?= 30s

# tuikit is a private module: fetch it from GitHub with your git
# credentials rather than the public module proxy.
export GOPRIVATE ?= github.com/arthurdaquinosilva/*

.PHONY: build run check test lint frames fuzz

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/quarry

run: build
	./bin/$(BINARY)

check: ## gofmt + vet + tests
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	go vet ./...
	go test ./...

test:
	go test ./...

lint: ## staticcheck
	go run honnef.co/go/tools/cmd/staticcheck@latest ./...

frames: ## print every view at every size
	TUIKIT_DUMP=1 go test ./internal/ui -run TestFramesFitTerminal -count=1 -v

fuzz: ## run every fuzz target for FUZZTIME each (default 30s)
	@for pkg in ./internal/conn; do \
		for t in $$(go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
			echo "== $$pkg $$t"; go test $$pkg -run '^$$' -fuzz "^$$t\$$" -fuzztime $(FUZZTIME) || exit 1; \
		done; \
	done
