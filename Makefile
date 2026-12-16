.PHONY: bench build serve \
	docling-up docling-down docling-logs postgres-up postgres-down

build:
	go build -o bin/rag ./cmd/rag

serve:
	go run ./cmd/rag serve

postgres-up:
	docker compose --profile postgres up -d postgres

postgres-down:
	docker compose --profile postgres down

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
