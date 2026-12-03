BIN := bin/minisearch
GOSRC := $(shell go env GOROOT)/src

.PHONY: build test cover bench bench-gosrc demo lint clean

build:
	go build -o $(BIN) ./cmd/minisearch

test:
	go test -race -count=1 ./...

cover:
	go test -coverprofile=coverage.out ./internal/...
	go tool cover -func=coverage.out | tail -1

bench:
	go test -run=^$$ -bench=. -benchmem ./internal/...

# Index the Go standard library and measure query latency on it.
bench-gosrc: build
	$(BIN) index -dir $(GOSRC) -ext .go -out gosrc.idx
	$(BIN) stats -index gosrc.idx
	$(BIN) bench -index gosrc.idx -queries 2000

demo: build
	$(BIN) index -dir $(GOSRC) -ext .go -out gosrc.idx
	$(BIN) serve -index gosrc.idx

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...

clean:
	rm -rf bin coverage.out *.idx
