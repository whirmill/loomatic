"""The Herdr provider (provider.py: mux_provider.Provider over the herdr CLI; layout.py: its tab layout over the
server's socket, which herdr-layout runs) and the Herdr entries of the multiplexer-neutral commands that live in the
mux library (docs/mux.md): mux-job (job.py) and the Herdr machine lister of `mux hosts` (hosts.py).

lane runs in-process on both backends; mux-layout and mux-service run the herdr component's herdr-layout and
herdr-service on Herdr;
mux-job's Herdr backend shares mux_job's core with the Rex one, so it lives here and herdr/bin/herdr-job runs it.
The Herdr modules it imports (herdr_events) sit beside it in the mux library, the directory its caller put on
sys.path.
"""
