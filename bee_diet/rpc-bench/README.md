# Bee Diet — Chunk RPC benchmarks

A reusable benchmark suite for evaluating chunk transfer across process boundaries in Bee. It isolates serialization, transport, RPC framework and storage overhead using single-chunk Put and Get workloads with configurable concurrency.

## Benchmark layers

| Layer | Scope |
| --- | --- |
| L0 — [Codec](codec/) | 11 serialization variants covering protobuf, gogo, vtprotobuf, pooling, custom binary frames, zero-copy decoding and JSON. |
| L1 — [Transport](transport/) | Raw byte transfer over TCP, Unix sockets, pipes and shared memory (spin polling and doorbell notification), with in-process controls. |
| L2 — [RPC](rpc/) | gRPC, Connect, JSON-RPC and custom framing over an in-memory store, including codec, connection-count and buffer ownership experiments. |
| L3 — [Storage integration](e2e/) | RPC integration with the actual Bee Storer, a direct-call baseline and configurable heap ballast for GC experiments. |

## Benchmark infrastructure

The shared infrastructure separates workload execution and measurement from the implementations under test.

| Component | Responsibility |
| --- | --- |
| [`internal/harness`](internal/harness/) | Fixed-operation workloads, concurrent execution, latency quantiles, throughput and process-level metrics. |
| [`internal/child`](internal/child/) | Child process lifecycle, readiness synchronization and a JSON control channel separate from the benchmark data path. |
| [`internal/fixture`](internal/fixture/) | Deterministic chunk generation and reusable buffers. |
| [`internal/store`](internal/store/) | In-memory storage for isolating RPC overhead. |

The harness supports independent client and server measurements of CPU time, allocations, peak RSS and GC activity. The suite also includes allocation profiling and correctness tests covering serialization, transport semantics, concurrent chunk integrity, buffer lifetime management and storage equivalence.

## Reusing and extending the suite

The measurement infrastructure can be reused independently of the particular codec, transport or RPC framework being evaluated.
