# Sourced by the scripts that read built code: code <contract> creation|runtime
# prints it as 0x hex. The verifier is a Yul object, which forge inspect
# doesn't find, so its code is read from its artifact.
code() {
  if [ "$1" = SlhDsaSha2_128sVerifier ]; then
    local key=bytecode
    [ "$2" = runtime ] && key=deployedBytecode
    jq -r ".$key.object" out/SlhDsaSha2_128sVerifier.yul/SlhDsaSha2_128sVerifier.json
  else
    local kind=bytecode
    [ "$2" = runtime ] && kind=deployedBytecode
    forge inspect "$1" "$kind"
  fi
}
