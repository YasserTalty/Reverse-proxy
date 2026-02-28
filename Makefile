# simple make targets for development

BINARY=go-proxy
MOCKBIN=mock

.PHONY: run run-debug test backend-mock backend-mock-stop build-mock

run:
	go run ./cmd/proxy

run-debug:
	go run ./cmd/proxy --debug

build-mock:
	go build -o $(MOCKBIN) ./cmd/mock

# start three mock backends in the background; ctrl-C or make backend-mock-stop to kill
backend-mock: build-mock
	@echo "starting mock backends on 8082,8083,8084"
	./$(MOCKBIN) 8082 &
	./$(MOCKBIN) 8083 &
	./$(MOCKBIN) 8084 &
	@echo "mocks running (use pkill or close terminal to stop)"

# unfortunately stopping background jobs portably is non-trivial; use pkill if available
backend-mock-stop:
	-pkill -f "./$(MOCKBIN)" || true

test:
	go test ./...
