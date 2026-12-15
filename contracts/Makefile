.PHONY: all tools build test test-ci check-opcodes check-artifacts check-chains test-copies proofs clean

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
# verifier's test copies are current, and one that the
# wallet pins exactly this build.
test-ci: tools test-copies check-opcodes check-chains check-artifacts
	FOUNDRY_PROFILE=ci forge test
	git diff --exit-code test/utils/VerifierCopies.json

# The wallet's pinned copies of the code (backend/pq) equal this build.
check-artifacts:
	./script/check-artifacts.sh

# The verifier's raw-bytecode WOTS+ chains are exactly the template in
# script/check_chains.py (--show prints it).
check-chains:
	python3 -I script/check_chains.py

check-opcodes: build
	./script/check-opcodes.sh

test-copies:
	./script/gen-test-copies.sh

# The Lean proofs of the verifier's word arithmetic (proofs/, needs elan),
# and a check that the Yul lines they model are still in the source.
proofs:
	cd proofs && lake build
	./proofs/check-sync.sh

clean:
	forge clean
	rm -rf tools/bin
