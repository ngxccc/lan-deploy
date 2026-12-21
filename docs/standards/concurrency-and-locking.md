# Concurrency & Locking

Applies to Go server, agent, multicast, winagent, deploy, pxe, netdiag, and desktop packages.

## Rules

| Invariant | Requirement |
|---|---|
| Mutex ownership | Document which fields a `sync.Mutex`/`sync.RWMutex` protects when non-obvious; keep critical sections short and free of blocking I/O or callbacks |
| Lock ordering | When acquiring multiple locks, establish and obey a single strict acquisition order to prevent deadlocks |
| Context & goroutine lifecycle | Every background goroutine must accept a `context.Context` or stop channel and terminate cleanly on shutdown |
| Shared state copies | Return value copies or deep clones of mutable slices/maps from locked getters rather than exposing internal pointers |
| Race verification | Run `make test-race` (all 10 concurrency-bearing packages) before merging concurrency changes |

## Channels & Streaming

- Close channels only from the sender side.
- Guard non-blocking fan-out sends (e.g., SSE subscribers) with `select` + `default` or cancellation so one slow client cannot stall the server.
