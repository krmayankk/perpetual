# Several languages, so agents have a real choice of tools without needing the network.
FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates chromium fonts-dejavu-core git make gcc g++ libc6-dev golang-go nodejs python3 python3-pytest \
  && rm -rf /var/lib/apt/lists/*
