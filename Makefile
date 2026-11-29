BINARY_NAME=godo
CMD_DIR=.

.PHONY: build run test lint actionlint clean

build:
	go build -o $(BINARY_NAME) ./$(CMD_DIR)

godo: build
	./$(BINARY_NAME)

act: did not match	golangci-lint run

test:
	go test ./...

clean:
	rm -f $(BINARY_NAME)


actionlint:
	go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
