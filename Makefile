BIN := bin/vibe-mcp

.PHONY: build test test-short vet docker run http

build:
	go build -o $(BIN) ./cmd/vibe-mcp

test:
	go test ./...

test-short:
	go test -short ./...

vet:
	go vet ./...

docker:
	docker build -t vibe-mcp:local .

run: build
	./$(BIN)

http: build
	./$(BIN) --http :8765
