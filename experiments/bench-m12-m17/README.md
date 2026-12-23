# Results for M11.5 to M17

Each folder holds `raw.jsonl` (one line per run) and `summary.md`. To reproduce one, from `anw/src`:

`go run ./cmd/simbench -suite tasks -seeds 10 -out ../../experiments/bench-m12-m17/tasks`

Seeds used: tasks, plans, org 10; duty 4; lessons 12; attack 5; core 10; cyber 20. `core` and `cyber` are in
`m11-repairs/`. The `core_before` runs lasted 180 s with a 60 s verdict window; `core_after` used 100 s and
20 s, so compare arms within a run rather than across the two.

`anwd_process_demo.py` starts four real `anwd` processes and a web server, then kills things. Put it in an
empty folder with a built `anwd.exe` (Windows only as written).
