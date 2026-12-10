.PHONY: frontend-check frontend-lint frontend-build frontend-test test vet build cross-build

frontend-check:
	cd web && npm run check

frontend-lint:
	cd web && npm run lint

frontend-build:
	cd web && npm run build

frontend-test:
	cd web && npm test

test: frontend-check frontend-lint frontend-build frontend-test
	go test ./...

vet:
	go vet ./...

build: frontend-build
	CGO_ENABLED=0 go build -o ordior .

cross-build: frontend-build
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o ordior-linux-amd64 .
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o ordior-linux-arm64 .
