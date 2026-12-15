.PHONY: all tools build test test-ci check-opcodes check-artifacts test-copies clean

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
test-ci: tools test-copies check-opcodes check-artifacts
	FOUNDRY_PROFILE=ci forge test
	git diff --exit-code test/utils/VerifierCopies.json

# The wallet's pinned copies of the code (backend/pq) equal this build.
check-artifacts:
	./script/check-artifacts.sh

check-opcodes: build
	./script/check-opcodes.sh

test-copies:
	./script/gen-test-copies.sh

clean:
	forge clean
	rm -rf tools/bin
