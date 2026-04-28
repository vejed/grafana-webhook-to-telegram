.DEFAULT_GOAL := run

.PHONY: build
build:
	go build -o bin/ .

.PHONY: run
run:
	go run . 127.0.0.1:8080
