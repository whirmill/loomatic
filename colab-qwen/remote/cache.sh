#!/usr/bin/env bash
# Runs on the Colab VM. Packs/unpacks compile caches (vLLM torch.compile, Inductor, Triton,
# FlashInfer JIT) so the next VM of the same GPU type skips recompiling. The caches key their
# own entries by model, vLLM/torch version and GPU arch: a miss just recompiles, never breaks.
# usage: cache.sh pack <out.tar.gz> | unpack <in.tar.gz>
set -eu
DIRS="root/.cache/vllm root/.cache/flashinfer root/.triton tmp/torchinductor_root"
case $1 in
  pack)
    cd /
    present=()
    for d in $DIRS; do [ ! -d "/$d" ] || present+=("$d"); done
    tar -czf "$2" "${present[@]}"
    du -sh "$2" | cut -f1
    ;;
  unpack)
    tar -xzf "$2" -C /
    echo "unpacked $(du -sh "$2" | cut -f1)"
    ;;
esac
