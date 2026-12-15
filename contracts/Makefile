.PHONY: all tools build test test-ci check-opcodes check-artifacts clean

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
# wallet pins exactly this build. The verifier's own tests, its chain
# template and its Lean proofs run in its repository, slh-dsa-sha2-128s-evm.
test-ci: tools check-opcodes check-artifacts
	FOUNDRY_PROFILE=ci forge test

# The wallet's pinned copies of the code (backend/pq) equal this build.
check-artifacts:
	./script/check-artifacts.sh

check-opcodes: build
	./script/check-opcodes.sh

clean:
	forge clean
	rm -rf tools/bin
