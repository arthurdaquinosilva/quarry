BINARY  := quarry
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
FUZZTIME ?= 30s

PREFIX  ?= /usr/local
MANDIR  ?= $(PREFIX)/share/man/man1

.PHONY: tap build run demo check test lint frames fuzz live live-down playground screenshots dist install

# Test servers for make live, in Docker (colima on macOS).
PG_URL    ?= postgres://postgres:quarry-test@localhost:55432/postgres
MYSQL_URL ?= mysql://root:quarry-test@localhost:53306/shop

build: ## build bin/quarry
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

lint: ## staticcheck, govulncheck and the man page
	go run honnef.co/go/tools/cmd/staticcheck@latest ./...
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...
	mandoc -T lint -W warning docs/quarry.1

tap: ## point the Homebrew formula in ../homebrew-quarry at VERSION (after make dist and the release)
	./scripts/tap.sh $(VERSION) ../homebrew-quarry

dist: ## release binaries: static Linux and macOS, amd64 and arm64
	rm -rf dist && mkdir -p dist
	@for os in linux darwin; do for arch in amd64 arm64; do \
		echo "dist/$(BINARY)-$$os-$$arch"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-$$os-$$arch ./cmd/quarry || exit 1; \
	done; done
	cd dist && shasum -a 256 $(BINARY)-* > SHA256SUMS
	@ls -lh dist

# install never builds as root: under sudo, go may not be on the PATH,
# and the module cache would end up owned by root. Build with make first,
# as yourself.
install: ## install the binary and man page under $(PREFIX): make, then sudo make install
	@if [ "$$(id -u)" != 0 ]; then $(MAKE) --no-print-directory build; \
	elif [ ! -x bin/$(BINARY) ]; then \
		echo "bin/$(BINARY) is not built: run make first, as yourself (not with sudo), then sudo make install"; exit 1; \
	fi
	install -d $(PREFIX)/bin $(MANDIR)
	install -m 0755 bin/$(BINARY) $(PREFIX)/bin/$(BINARY)
	install -m 0644 docs/quarry.1 $(MANDIR)/quarry.1

frames: ## print every view at every size
	TUIKIT_DUMP=1 go test ./internal/ui -run TestFramesFitTerminal -count=1 -v

fuzz: ## run every fuzz target for FUZZTIME each (default 30s)
	@for pkg in ./internal/conn ./internal/sqltext ./internal/safe ./internal/spill ./internal/complete ./internal/profile ./internal/plan ./internal/history ./internal/transfer ./internal/schemadiff ./internal/db ./internal/check ./internal/checkrun; do \
		for t in $$(go test -list '^Fuzz' $$pkg | grep '^Fuzz'); do \
			echo "== $$pkg $$t"; go test $$pkg -run '^$$' -fuzz "^$$t\$$" -fuzztime $(FUZZTIME) || exit 1; \
		done; \
	done

playground: ## a made-up shop in the test PostgreSQL to try quarry on: quarry playground
	@docker start quarry-pg >/dev/null 2>&1 || docker run -d --name quarry-pg -e POSTGRES_PASSWORD=quarry-test -p 55432:5432 postgres:17-alpine -c shared_preload_libraries=pg_stat_statements >/dev/null
	@until docker exec quarry-pg pg_isready -U postgres -q; do sleep 1; done
	@echo "select 'create database playground' where not exists (select from pg_database where datname = 'playground') \\gexec" | docker exec -i quarry-pg psql -U postgres -q
	docker exec -i quarry-pg psql -U postgres -d playground -v ON_ERROR_STOP=1 -q < testdata/playground.sql
	@echo "loaded: postgres://postgres@localhost:55432/playground (password quarry-test), schemas shop and shop_old"

live: ## start PostgreSQL and MySQL in Docker and test against them
	@docker start quarry-pg >/dev/null 2>&1 || docker run -d --name quarry-pg -e POSTGRES_PASSWORD=quarry-test -p 55432:5432 postgres:17-alpine -c shared_preload_libraries=pg_stat_statements >/dev/null
	@docker start quarry-mysql >/dev/null 2>&1 || docker run -d --name quarry-mysql -e MYSQL_ROOT_PASSWORD=quarry-test -e MYSQL_DATABASE=shop -p 53306:3306 mysql:8.4 >/dev/null
	QUARRY_PG=$(PG_URL) QUARRY_MYSQL=$(MYSQL_URL) go test ./internal/db -run Live -count=1 -v

live-down: ## remove the test servers
	docker rm -f quarry-pg quarry-mysql

screenshots: ## write docs/*.svg from the demo database
	@mkdir -p docs
	QUARRY_SCREENSHOTS=$(CURDIR)/docs go test ./internal/ui -run TestScreenshots -count=1
