.PHONY: all tools build test test-ci check-opcodes check-artifacts worst-case clean

all: build test

# The Go test signer the Foundry tests call through vm.ffi.
tools: tools/bin/pqsign
tools/bin/pqsign: tools/pqsign/main.go tools/pqsign/go.mod
	cd tools/pqsign && go build -o ../bin/pqsign .

build:
	forge build

test: tools
	forge test

# CI: more fuzz and invariant runs, the opcode gate, a check that the
# worst-case verifier copy matches the vendored library, and one that the
# wallet pins exactly this build.
test-ci: tools worst-case check-opcodes check-artifacts
	FOUNDRY_PROFILE=ci forge test
	git diff --exit-code test/utils/SlhDsaWorstCase.sol

# The wallet's pinned copies of the code (backend/pq) equal this build.
check-artifacts:
	./script/check-artifacts.sh

check-opcodes: build
	./script/check-opcodes.sh

worst-case:
	./script/gen-worst-case.sh

clean:
	forge clean
	rm -rf tools/bin
