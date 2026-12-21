BIN := bin/ward
ROOTFS := /tmp/ward-rootfs

.PHONY: build rootfs run test site clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN) .

rootfs: build
	rm -rf $(ROOTFS)
	mkdir -p $(ROOTFS)/bin $(ROOTFS)/tmp
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(ROOTFS)/bin/warddemo ./cmd/warddemo

run: rootfs
	./$(BIN) run --rootfs $(ROOTFS) --hostname ward-demo --trace /tmp/ward-trace.json

test:
	go vet ./...
	go test ./...

# Re-records the live page from this machine: the runs, the timings, the code
# snippets and the README's step and timing tables. Fails if a quoted snippet no
# longer matches the source.
site: build
	python3 tools/build-site.py

clean:
	rm -rf bin
