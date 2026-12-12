"""Herdr backends of the multiplexer-neutral commands that live in the mux library (docs/mux.md): mux-job (job.py).

lane, mux-layout and mux-service run the herdr component's herdr-lane, herdr-layout and herdr-service on Herdr;
mux-job's Herdr backend shares mux_job's core with the Rex one, so it lives here and herdr/bin/herdr-job runs it.
The Herdr modules it imports (herdr_events) sit beside it in the mux library, the directory its caller put on
sys.path.
"""
