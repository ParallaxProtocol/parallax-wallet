.PHONY: all tools build test test-ci test-relayer check-opcodes worst-case clean

all: build test

# The Go test signer the Foundry tests call through vm.ffi.
tools: tools/bin/pqsign
tools/bin/pqsign: tools/pqsign/main.go tools/pqsign/go.mod
	cd tools/pqsign && go build -o ../bin/pqsign .

build:
	forge build

test: tools
	forge test

# CI: more fuzz and invariant runs, the opcode gate, and a check that the
# worst-case verifier copy matches the vendored library.
test-ci: tools worst-case check-opcodes
	FOUNDRY_PROFILE=ci forge test
	git diff --exit-code test/utils/SlhDsaWorstCase.sol

# The reference relayer, against an in-process Berlin node; needs a
# parallax-wallet checkout next to this repository.
test-relayer:
	cd relayer && go vet ./... && go test -race ./...

check-opcodes: build
	./script/check-opcodes.sh

worst-case:
	./script/gen-worst-case.sh

clean:
	forge clean
	rm -rf tools/bin
