# Several languages, so the agent has a real choice of stack without needing the network.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates git make gcc g++ libc6-dev golang-go nodejs python3 python3-pytest \
  && rm -rf /var/lib/apt/lists/*
