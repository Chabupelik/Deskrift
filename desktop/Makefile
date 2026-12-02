.PHONY: native build run

native:
	powershell -ExecutionPolicy Bypass -File native/build.ps1

build:
	go build -ldflags="-H=windowsgui -s -w" -o deskrift.exe ./cmd/deskrift

run:
	go run ./cmd/deskrift

