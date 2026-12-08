.PHONY: build cli install dashboard demo dev dev-firecracker dev-firecracker-stop test release
build: dashboard install

cli:
	mkdir -p dist
	go build -trimpath -o dist/one ./cmd/one

install: cli
	node scripts/install-local.mjs

dashboard:
	npm ci --prefix web
	npm run build --prefix web

dev:
	node scripts/dev.mjs

dev-firecracker:
	ONE_DEV_PROVIDER=firecracker node scripts/dev.mjs

dev-firecracker-stop:
	sh scripts/dev-firecracker.sh stop

demo: build
	./dist/one serve --demo

test:
	go test -race ./...
	npm run typecheck --prefix web

release:
	sh scripts/release.sh

.PHONY: parity
parity:
	node scripts/parity.mjs
