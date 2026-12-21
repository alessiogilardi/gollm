# gollm

`gollmd` is an OpenAI-compatible LLM gateway in one Go binary, sized for a Raspberry Pi 3.
`README.md` holds the package map, the config and subprocess contracts, and the reasons behind each
design decision: read it before changing behaviour.

Before working on performance or on a new feature, read `docs/obiettivi.md`: the proposed goals
(P1–P4, F1–F5), their acceptance tests and the delivery order. Its thresholds are still proposals.

## Constraints

- One static binary (CGO off) with the dashboard embedded. YAML is the only direct dependency:
  build on the standard library, and ask before adding a module.
- The gateway runs with no database and no mandatory disk writes.
- Every structure keyed by client input is bounded (model names arrive through `provider/model`).
- Failover ends at the first byte written to the client.
- A `Config` is immutable after `Parse`. State that must survive a reload lives in `router` or `metrics`.
- Logs, metrics, `/stats` and error bodies carry neither keys, nor prompts, nor upstream error bodies.
- Existing config files, `/stats` fields and Prometheus metric meanings keep working: add new ones
  beside them.

## Working here

- `make check` must pass before a change is done (gofmt, vet, tests with the race detector).
- A change on the request path also needs a before/after `tools/memtest` run, with 4096 and 204800
  byte prompts. Read its output for `incomplete stream`: it exits 0 even when streams fail.
- Tests use local fake upstreams. `examples/smoke.py` calls the real providers and spends quota:
  run it only when asked.
- `.env` holds real keys: leave it unread. `example.env` shows its shape.
- Code, comments and commit messages are in English; `README.md`, `docs/` and the dashboard text are
  in Italian. Update `README.md` in the same change as the behaviour it describes.
