#!/usr/bin/env bash
# Runs on the Colab VM. Starts vLLM detached on 127.0.0.1:8000 (reachable only through the SSH tunnel).
# Model-agnostic: parsers, quant flags, spec decode etc. come from the profile as extra args.
# usage: [GPU_UTIL=0.90] serve.sh <tag> <model_dir> <served_name> <max_len> [vllm args...]
# log: /content/logs/vllm-<tag>.log
set -u
tag=$1; model=$2; served=$3; max_len=$4; shift 4
pkill -f "[v]llm serve" 2>/dev/null; sleep 3
# FlashInfer JIT-compiles kernels on first use: needs ninja + nvcc on PATH.
export PATH=/content/venv/bin:/usr/local/cuda/bin:$PATH CUDA_HOME=/usr/local/cuda
nohup /content/venv/bin/vllm serve "$model" \
  --host 127.0.0.1 --port 8000 \
  --served-model-name "$served" \
  --max-model-len "$max_len" \
  --gpu-memory-utilization "${GPU_UTIL:-0.90}" \
  "$@" > "/content/logs/vllm-$tag.log" 2>&1 &
echo "started $tag pid $!"
