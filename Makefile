.PHONY: native web build test
native:
	python3 scripts/setup-native.py
web:
	cd web && npm ci && npm run build
build: native web
	mkdir -p bin
	sh scripts/go.sh build -o bin/cmdb ./cmd/cmdb
test: native web
	sh scripts/go.sh test ./...
