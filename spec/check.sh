#!/usr/bin/env bash
# Checks the gate design, then checks that a known-wrong design is caught.
set -euo pipefail
cd "$(dirname "$0")"
jar=../tools/tla2tools.jar
if [ ! -f "$jar" ]; then
  mkdir -p ../tools
  curl -fsSL -o "$jar" https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
fi
echo "936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88  $jar" | sha256sum -c --quiet -
tlc() { java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers auto -metadir "$(mktemp -d)" -config "$1.cfg" Gate.tla; }
trap "rm -rf *_TTrace_*" EXIT

good=$(tlc Gate) || { echo "$good"; echo "FAIL: the design breaks a rule"; exit 1; }
grep -E "No error has been found|distinct states found" <<<"$good"
if out=$(tlc GateBroken 2>&1); then echo "FAIL: the broken design passed"; exit 1; fi
grep -q "is violated" <<<"$out" || { echo "$out"; echo "FAIL: broken for the wrong reason"; exit 1; }
echo "ok: the real design holds; the check-then-act design is caught ($(grep -m1 'is violated' <<<"$out"))"
