#!/bin/bash
# Compile the client transport and snapshot decoder from the adjacent checkout.
set -euo pipefail
cd "$(dirname "$0")/.."
root=${ROOTSHELL_SRC:-../rootshell}
app="$root/rootshell"
src="$app/Features/Rex"
kit="$root/.local-packages/ghosttykit-rootshell"
framework=$(sed -n 's|.*path: "\(Artifacts/Standalone/.*\.xcframework\)".*|\1|p' "$kit/Package.swift" | head -1)
lib="$kit/$framework/ios-arm64_x86_64-maccatalyst"
if [[ -z "$framework" || ! -d "$lib/Headers" ]]; then
    echo "Missing the standalone GhosttyKit Mac Catalyst framework in $kit" >&2
    exit 1
fi
sdk=$(xcrun --sdk macosx --show-sdk-path)
mkdir -p .build
swiftc -module-cache-path .build/swift-cache -target "$(uname -m)-apple-ios17.0-macabi" \
  -sdk "$sdk" -I "$lib/Headers" -L "$lib" -lghostty-catalyst \
  -F "$sdk/System/iOSSupport/System/Library/Frameworks" -L "$sdk/System/iOSSupport/usr/lib" \
  -framework UIKit -framework Metal -framework CoreText -framework CoreGraphics \
  -framework QuartzCore -framework IOSurface -framework UniformTypeIdentifiers -lc++ -lz \
  -o .build/smoke tests/rootshell/Smoke.swift \
  "$app"/Core/{Helper/FileDescriptorBytePipe,Ghostty/GhosttySnapshotRestore,Keybinds/HardwareKeyboardText}.swift \
  "$src"/{Transport/RexTransport,RexInput,Protocol/Rex{Wire,Methods,Models,ServerLocation,KeyBindings,ClientActions,WebSocket,ControlChannel,TerminalStreamParser,DataStream,Tar,TransferMethods,FileTransfer}}.swift

bin=${ROOTPLEX_BIN:-./rootplex}
if [[ "$bin" != /* ]]; then bin="$PWD/$bin"; fi
temp=$(mktemp -d /tmp/rootplex-swift.XXXXXXXX)
socket="$temp/server.sock"
export XDG_CONFIG_HOME="$temp/config"
TMPDIR="$temp" HOME="$temp" SHELL=/bin/sh "$bin" server run --listen "$socket" --state-dir "$temp/state" --config /dev/null --restore=false >"$temp/log" 2>&1 &
pid=$!
cleanup() {
    kill "$pid" 2>/dev/null || true
    wait "$pid" || true
    rm -rf "$temp"
}
trap cleanup EXIT
for i in {1..200}; do
    if [[ -S "$socket" ]]; then
        "$bin" -S "$socket" new test --shell=none -- /bin/cat
        (cd -P "$temp" && HOME="$PWD" CLAUDE_CONFIG_DIR="" "$bin" sim on)
        .build/smoke "$socket" 31
        .build/smoke "$socket"
        exit 0
    fi
    kill -0 "$pid" 2>/dev/null || break
    sleep .025
done
cat "$temp/log" >&2
exit 1
