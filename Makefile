.PHONY: native web build test
native:
	python3 scripts/setup-native.py
web:
	cd web && npm ci && npm run build
build: native web
	mkdir -p bin
	sh scripts/go.sh build -o bin/cmdb$$(go env GOEXE) ./cmd/cmdb
	@if [ -f .cache/native/lbug_shared.dll ]; then cp .cache/native/lbug_shared.dll bin/; fi
test: native web
	sh scripts/go.sh test ./...

.PHONY: fts
fts: native
	bash scripts/build-fts.sh
	mkdir -p bin
	cp .cache/native/libfts.lbug_extension bin/
