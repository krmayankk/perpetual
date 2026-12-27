#!/usr/bin/env bash
# Checks each design, then checks that a known-wrong version of it is caught.
set -euo pipefail
cd "$(dirname "$0")"
jar=../tools/tla2tools.jar
if [ ! -f "$jar" ]; then
  mkdir -p ../tools
  curl -fsSL -o "$jar" https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
fi
echo "936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88  $jar" | sha256sum -c --quiet -
tlc() { java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers auto -metadir "$(mktemp -d)" -config "$2.cfg" "$1.tla"; }
trap "rm -rf *_TTrace_*" EXIT

# Each model must hold, and its deliberately broken twin must be caught.
for model in Gate Lease; do
  good=$(tlc $model $model) || { echo "$good"; echo "FAIL: $model breaks a rule"; exit 1; }
  states=$(grep -oE "[0-9]+ distinct states" <<<"$good" | tail -1)
  if bad=$(tlc $model ${model}Broken 2>&1); then echo "FAIL: the broken $model passed"; exit 1; fi
  caught=$(grep -m1 -oE "(Invariant|property) [A-Za-z]+ is violated" <<<"$bad") \
    || { echo "$bad"; echo "FAIL: ${model}Broken failed for the wrong reason"; exit 1; }
  echo "ok: $model holds in all $states; its broken twin is caught ($caught)"
done
