#!/bin/bash
# Pass a dedicated, booted iPhone 17 simulator UDID. Use a portrait iPad Air with --pointer for pointer tests.
set -eu
cd "$(dirname "$0")"
device=${1:?provide a test simulator UDID}
sim() { "${ROOTPLEX:-rootplex}" sim --device "$device" "$@"; }
tmp=$(mktemp -d)
app="$tmp/GestureProbe.app"
mkdir "$app"
cp Info.plist "$app"
xcrun --sdk iphonesimulator clang -fobjc-arc -mios-simulator-version-min=17.0 -framework UIKit -framework Foundation Probe.m -o "$app/GestureProbe"
sim install "$app"
trap 'sim uninstall dev.rootplex.GestureProbe; rm -rf "$tmp"' EXIT
sim relaunch dev.rootplex.GestureProbe --env PROBE=1 -- -UITesting
expect() {
  sim wait --label "$1" --for 10s
}
expect ready
if [[ ${2:-} == --pointer ]]; then
  sim hover 600 450 --modifiers shift --duration 300ms
  expect shift-hover
  sim hover --id status
  expect plain-hover
  sim click 600 800 --modifiers shift
  expect shift-click
  sim drag 600 800 1100 800 --modifiers option --hold 700ms
  expect option-drag
  sim pointer move 320 210
  expect plain-hover
  sim pointer hide
  exit 0
fi
# The text tests replace the simulator clipboard.
sim tap 600 1100 --count 2
expect double
sim longpress 600 1100
expect hold
sim swipe 300 1100 900 1100
expect pan
sim pinch 600 1100 100 350
expect pinch
sim twist 600 1100 250 90
expect twist
sim drag 300 1100 900 1100 --hold 700ms --duration 300ms
expect drag
sim gesture '[[[300,1100],[400,1200],[850,1100]]]'
expect pan
sim tap --id field
sim type 'café 🐈'
expect 'typed:café 🐈'
sim clear
sim wait --gone --label 'typed:café 🐈'
expect 'typed:'
