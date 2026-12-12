BINARY  := quarry
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
FUZZTIME ?= 30s

# tuikit is a private module: fetch it from GitHub with your git
# credentials rather than the public module proxy.
export GOPRIVATE ?= github.com/arthurdaquinosilva/*

.PHONY: build run demo check test lint frames fuzz live live-down screenshots

# Test servers for make live, in Docker (colima on macOS).
PG_URL    ?= postgres://postgres:quarry-test@localhost:55432/postgres
MYSQL_URL ?= mysql://root:quarry-test@localhost:53306/shop

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/quarry

run: build
	./bin/$(BINARY)

demo: build ## open the made-up shop database
	./bin/$(BINARY) --demo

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
	@for pkg in ./internal/conn ./internal/sqltext ./internal/safe ./internal/spill ./internal/complete; do \
		for t in $$(go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
			echo "== $$pkg $$t"; go test $$pkg -run '^$$' -fuzz "^$$t\$$" -fuzztime $(FUZZTIME) || exit 1; \
		done; \
	done

live: ## start PostgreSQL and MySQL in Docker and test against them
	@docker start quarry-pg >/dev/null 2>&1 || docker run -d --name quarry-pg -e POSTGRES_PASSWORD=quarry-test -p 55432:5432 postgres:17-alpine >/dev/null
	@docker start quarry-mysql >/dev/null 2>&1 || docker run -d --name quarry-mysql -e MYSQL_ROOT_PASSWORD=quarry-test -e MYSQL_DATABASE=shop -p 53306:3306 mysql:8.4 >/dev/null
	QUARRY_PG=$(PG_URL) QUARRY_MYSQL=$(MYSQL_URL) go test ./internal/db -run Live -count=1 -v

live-down: ## remove the test servers
	docker rm -f quarry-pg quarry-mysql

screenshots: ## write docs/*.svg from the demo database
	@mkdir -p docs
	QUARRY_SCREENSHOTS=$(CURDIR)/docs go test ./internal/ui -run TestScreenshots -count=1
