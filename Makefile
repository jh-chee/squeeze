.PHONY: build release ui test run dev clean

build: ui
	mkdir -p bin
	CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o bin/squeeze ./cmd/squeeze

release: ui
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags="-s -w" -o dist/squeeze-linux-amd64 ./cmd/squeeze
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags="-s -w" -o dist/squeeze-windows-amd64.exe ./cmd/squeeze
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags="-s -w" -o dist/squeeze-macos-amd64 ./cmd/squeeze
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -buildvcs=false -trimpath -ldflags="-s -w" -o dist/squeeze-macos-arm64 ./cmd/squeeze

ui:
	npm --prefix web run build

test: ui
	go test ./...

run: ui
	go run -buildvcs=false ./cmd/squeeze

dev: ui
	go run ./cmd/squeeze -root .

clean:
	rm -rf bin dist internal/ui/dist
