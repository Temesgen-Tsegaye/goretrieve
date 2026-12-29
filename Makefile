.PHONY: bench build serve web-install web-dev web-build web-lint \
	docling-up docling-down docling-logs postgres-up postgres-down \
	neo4j-up neo4j-down neo4j-logs

build:
	go build -o bin/goretrieve ./cmd/server

serve:
	go run ./cmd/server

web-install:
	cd web && npm install

web-dev:
	cd web && npm run dev

web-build:
	cd web && npm run build

web-lint:
	cd web && npm run lint

postgres-up:
	docker compose --profile postgres up -d postgres

postgres-down:
	docker compose --profile postgres down

neo4j-up:
	docker compose --profile neo4j up -d neo4j

neo4j-down:
	docker compose --profile neo4j down

neo4j-logs:
	docker compose logs -f neo4j

docling-up:
	docker compose up -d docling

docling-down:
	docker compose down

docling-logs:
	docker compose logs -f docling

# Run each benchmark in its own process so peak RSS (VmHWM) is measured for
# that size alone. BENCH_TIME=1x gives a quick single-iteration run.
BENCH_TIME ?= 3x
BENCHES = \
	BenchmarkBasicText/1MB \
	BenchmarkBasicText/50MB \
	BenchmarkBasicText/500MB \
	BenchmarkAdvancedMarkdown/1MB \
	BenchmarkAdvancedMarkdown/50MB \
	BenchmarkAdvancedMarkdown/500MB

bench:
	@set -e; for b in $(BENCHES); do \
		printf '\n=== %s ===\n' "$$b"; \
		go test ./internal/parser -run '^$$' -bench "^$$b$$" -benchmem -benchtime=$(BENCH_TIME) -count=1; \
	done
