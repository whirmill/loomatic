#!/usr/bin/env bash
# Runs on the Colab VM. Installs vLLM in its own venv and pulls checkpoints in parallel.
# Idempotent: finished steps leave /content/logs/*.done markers and are skipped.
# usage: [VLLM_VERSION=0.32.0] [HF_INCLUDE="pat1 pat2"] [HF_REVISION=<40-hex>] setup.sh [--no-wait] <hf_repo>...
#   (--no-wait: start downloads, return at once; HF_REVISION pins the catalog revision of a single-model load)
# vLLM is pinned so compile caches carried between VMs stay valid; install.done holds the version.
# Progress: /content/logs/{install,dl-*}.log
set -u
wait=1; [ "${1:-}" = "--no-wait" ] && { wait=0; shift; }
mkdir -p /content/logs /content/models
cd /content || exit 1

VLLM_VERSION=${VLLM_VERSION:-0.32.0}
# A step already running (an earlier setup.sh, e.g. from a failed or repeated start) is left alone, never doubled.
if [ "$(cat /content/logs/install.done 2>/dev/null)" != "$VLLM_VERSION" ] && ! pgrep -f "[u]v (venv|pip install) .*/content/venv" >/dev/null; then
  (
    uv venv /content/venv --python 3.13 --allow-existing \
      && uv pip install --python /content/venv/bin/python "vllm==$VLLM_VERSION" \
      && /content/venv/bin/python -c "import vllm, torch; print('vllm', vllm.__version__, 'torch', torch.__version__, 'cuda', torch.cuda.is_available())" \
      && echo "$VLLM_VERSION" > /content/logs/install.done
  ) > /content/logs/install.log 2>&1 &
fi

for repo in "$@"; do
  name=${repo//\//--}   # org--name: repos sharing a basename (e.g. two *-NVFP4 builds) must not collide
  [ -f "/content/logs/dl-$name.done" ] && continue
  pgrep -f "[h]f download $repo " >/dev/null && continue
  (
    # hf takes ONE glob per --include (extra words become literal FILENAMES); globs are for hf, not this shell
    inc=(); set -f; for pat in ${HF_INCLUDE:-}; do inc+=(--include "$pat"); done; set +f
    rev=(); [ -z "${HF_REVISION:-}" ] || rev=(--revision "$HF_REVISION")
    hf download "$repo" --local-dir "/content/models/$name" "${inc[@]}" "${rev[@]}" \
      && touch "/content/logs/dl-$name.done"
  ) > "/content/logs/dl-$name.log" 2>&1 &
done

[ "$wait" = 1 ] && wait
find /content/logs -maxdepth 1 -name '*.done' -exec basename {} \;
exit 0   # progress and failures are read from the markers and logs (probe.sh), not from this exit code
