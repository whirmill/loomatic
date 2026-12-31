#!/usr/bin/env bash
# Runs on the Vast instance. Prepares the profile's runtime and downloads the pinned, checksum-verified model,
# in parallel (CPU-bound build/install, network-bound download):
#   llama.cpp: builds the pinned commit for the profile's CUDA arch(s);
#   vllm:      installs the pinned vLLM into its own uv environment (Python 3.13), as the Colab kit does; with
#              VLLM_WHEELS + VLLM_WHEEL_SHA256, the nightly wheel of that commit pinned by SHA-256.
# Idempotent: finished steps leave logs/*.done markers (holding what they built/fetched) and are skipped;
# a step still running is left alone, never doubled. Progress: logs/{build,download}.log, read by probe.sh.
# Inputs (pushed by vast-llm): setup.env (RUNTIME_KIND RUNTIME_URL RUNTIME_COMMIT CUDA_ARCH VLLM_VERSION UV_VERSION
# [VLLM_WHEELS VLLM_WHEEL_SHA256]),
# manifest.json.
set -u
W=${VAST_LLM_WORKDIR:-/workspace/vast-llm} # override only for tests
cd "$W" || exit 1
mkdir -p logs model
# shellcheck source=/dev/null
. ./setup.env

running() { [ -f "logs/$1.pid" ] && kill -0 "$(cat "logs/$1.pid")" 2>/dev/null; }
system_python() { if [ -x /venv/main/bin/python ]; then echo /venv/main/bin/python; else echo python3; fi; }

# The wheel pin is part of the build: re-pinning wheels_sha256 at the same version reinstalls and checks the hash.
if [ "$RUNTIME_KIND" = vllm ]; then build_id="vllm $VLLM_VERSION${VLLM_WHEELS:+ $VLLM_WHEELS ${VLLM_WHEEL_SHA256:-}}"; else build_id="$RUNTIME_COMMIT sm_$CUDA_ARCH"; fi
if [ "$(cat logs/build.done 2>/dev/null)" != "$build_id" ] && ! running build; then
  rm -f logs/build.done logs/build.failed
  # The step body runs in its own subshell, not inside `( ... ) || touch failed`: bash ignores set -e in any
  # command of an || list, so a failed download or compile went on and wrote build.done (live: swift-q8-1m,
  # "llama-server: No such file or directory" after a 34 s "build").
  (
    (
      set -e
      if [ "$RUNTIME_KIND" = vllm ]; then
        [ -x uv-env/bin/uv ] || { "$(system_python)" -m venv uv-env && uv-env/bin/pip install -q --disable-pip-version-check "uv==$UV_VERSION"; }
        uv-env/bin/uv venv "$W/vllm" --python 3.13 --allow-existing
        # Pin the exact wheel URL by content hash (no extra index, so only vllm comes from wheels.vllm.ai).
        # The bucket serves the local version '+' as '%2B'; literal '+' returns 404.
        if [ -n "${VLLM_WHEELS:-}" ]; then
          [ -n "${VLLM_WHEEL_SHA256:-}" ] || {
            echo 'VLLM_WHEEL_SHA256 is required with VLLM_WHEELS' >&2; exit 1
          }
          req="vllm @ https://wheels.vllm.ai/$VLLM_WHEELS/vllm-${VLLM_VERSION//+/%2B}-cp38-abi3-manylinux_2_28_x86_64.whl#sha256=$VLLM_WHEEL_SHA256"
        else
          req="vllm==$VLLM_VERSION"
        fi
        uv-env/bin/uv pip install --python "$W/vllm/bin/python" "$req"
        vllm/bin/python -c "import vllm, torch; print('vllm', vllm.__version__, 'torch', torch.__version__, 'cuda', torch.cuda.is_available())"
      else
        curl -fsSL "$RUNTIME_URL/archive/$RUNTIME_COMMIT.tar.gz" -o runtime.tar.gz
        rm -rf runtime && mkdir runtime
        tar -xzf runtime.tar.gz --strip-components=1 -C runtime
        # No embedded web UI: from a source archive (no build number) llama.cpp fetches the latest prebuilt UI from
        # Hugging Face, which no longer matches the assets the pinned commit checks (live, November 2026: "UI: missing
        # required asset(s)"); the API server does not need it.
        cmake -S "$W/runtime" -B "$W/runtime/build" -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
          -DGGML_CUDA=ON -DCMAKE_CUDA_ARCHITECTURES="$CUDA_ARCH" -DLLAMA_USE_PREBUILT_UI=OFF -DLLAMA_BUILD_UI=OFF
        # nproc shows the host's cores; the container gets a CPU quota (4.6 of 32 cores seen on an A6000 offer).
        jobs=$(nproc)
        if read -r quota period </sys/fs/cgroup/cpu.max 2>/dev/null && [ "$quota" != max ]; then
          share=$(((quota + period - 1) / period))
          [ "$share" -ge "$jobs" ] || jobs=$share
        fi
        [ "$jobs" -le 32 ] || jobs=32 # nvcc per-job memory: the October trial used 24
        cmake --build "$W/runtime/build" --config Release -j "$jobs" --target llama-server
        runtime/build/bin/llama-server --version
      fi
    ) >logs/build.log 2>&1
    rc=$?
    if [ "$rc" = 0 ]; then echo "$build_id" >logs/build.done; else
      echo "exit $rc" >>logs/build.log
      touch logs/build.failed
    fi
  ) &
  echo $! >logs/build.pid
fi

fetched=$(python3 -I -c 'import json; m = json.load(open("manifest.json")); print(m["repository"] + "@" + m["revision"])')
if [ "$(cat logs/download.done 2>/dev/null)" != "$fetched" ] && ! running download; then
  # A different model must never mix with files left by another one.
  [ ! -f logs/download.done ] || rm -rf model
  rm -f logs/download.done logs/download.failed
  mkdir -p model
  (
    (
      set -e
      if [ ! -x venv/bin/python ]; then
        "$(system_python)" -m venv venv
        venv/bin/python -m pip install -q --disable-pip-version-check 'huggingface_hub[hf_xet]==0.35.3'
      fi
      venv/bin/python -I fetch.py "$W"
    ) >logs/download.log 2>&1
    rc=$?
    if [ "$rc" = 0 ]; then echo "$fetched" >logs/download.done; else
      echo "exit $rc" >>logs/download.log
      touch logs/download.failed
    fi
  ) &
  echo $! >logs/download.pid
fi
exit 0
