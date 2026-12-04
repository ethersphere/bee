---
SWIP: <to be assigned>
title: Chunk RPC
author: Calin Martinconi (@martinconic)
discussions-to: <URL>
status: Draft
type: Standards Track
category: Interface
created: 2026-12-04
---

# Chunk RPC

## Simple Summary

An RPC contract to put chunks into a Swarm node and get chunks out of it.

## Motivation

Everything users store in Swarm is built from chunks; files, manifests and feeds are conventions on top of them. Programs that implement those conventions need a node only to read and write chunks. bee offers that today only inside its HTTP API; vertex offers a chunk service of its own. A small, shared contract lets such programs run against any node, wherever they live.

## Specification

The contract is described in protobuf. The description fixes the operations, their messages and their meaning. It does not prescribe a transport: gRPC, another RPC framework, file IPC, or a direct in-process call are all valid bindings.

```proto
syntax = "proto3";
package swarm.chunk.v1;

service Chunk {
  rpc RetrieveChunk(RetrieveChunkRequest) returns (RetrieveChunkResponse);
  rpc UploadChunk(UploadChunkRequest)     returns (UploadChunkResponse);
  rpc HasChunk(HasChunkRequest)           returns (HasChunkResponse);
}

enum ChunkType { CHUNK_TYPE_CONTENT = 0; CHUNK_TYPE_SINGLE_OWNER = 1; }
enum Cache { CACHE_DEFAULT = 0; CACHE_DISABLE = 1; CACHE_ENABLE = 2; }
enum Code {
  CODE_UNSPECIFIED = 0; CODE_NOT_FOUND = 1; CODE_UNAVAILABLE = 2;
  CODE_INVALID = 3; CODE_BUSY = 4; CODE_INTERNAL = 5;
}

message ChunkError { bytes address = 1; string message = 2; Code code = 3; }

message RetrieveChunkRequest  { bytes address = 1; Cache cache = 2; }
message RetrievedChunk        { bytes address = 1; bytes data = 2; bytes stamp = 3; bytes served_by = 4; }
message RetrieveChunkResponse { oneof result { RetrievedChunk chunk = 1; ChunkError error = 2; } }

message UploadChunkRequest  { bytes data = 1; bytes stamp = 2; bytes address = 3; ChunkType chunk_type = 4; }
message UploadReceipt       { bytes address = 1; bytes storer = 2; bytes signature = 3; bytes nonce = 4; uint32 storage_radius = 5; }
message UploadChunkResponse { oneof result { UploadReceipt receipt = 1; ChunkError error = 2; } }

message HasChunkRequest  { bytes address = 1; }
message HasChunkResponse { bytes address = 1; bool exists = 2; ChunkError error = 3; }
```

**Chunk data.**
- CAC: `span ‖ payload`.
- SOC: `id ‖ signature ‖ span ‖ payload`.

**RetrieveChunk.**
- The node looks locally, then on the network.
- It returns only data that verifies against the address.
- `stamp` and `served_by` (the peer that delivered the chunk) are optional.
- `cache` is a hint whether a fetched chunk is kept locally.

**UploadChunk.**
- The chunk arrives already stamped: stamps are issued by the caller, not by the node.
- The data MUST be a valid CAC or SOC for `address`. `CHUNK_TYPE_CONTENT` (0) means the address decides; `CHUNK_TYPE_SINGLE_OWNER` is checked.
- The node pushes the chunk and replies once a storer has taken custody. The receipt's `storer` is the overlay recovered from the receipt signature.

**HasChunk.** Local only; never touches the network.

**Errors.** A failed operation returns a `ChunkError` carrying the address it concerns:

| code | meaning | caller |
|---|---|---|
| `NOT_FOUND` | responsible peers were asked; none had the chunk | may retry later |
| `UNAVAILABLE` | no usable peer, or postage not yet synced | may retry later |
| `INVALID` | bad address, data, type or stamp | must not retry unchanged |
| `BUSY` | the node is over capacity | retry with back-off |
| `INTERNAL` | anything else | may retry |

**Bulk forms.** A binding MAY carry many operations at once (streams, batches). If it does, every item keeps the semantics above:
- replies are keyed by address and may arrive in any order;
- a failed item does not end the others.

## Rationale

- **Shape.** Messages and field numbers follow vertex's chunk service (`vertex.swarm.chunk.v1`), the only chunk RPC with an independent client today (dipper). vertex conforms by renaming its package. The additions are only error codes, a cache hint and an error on `HasChunk`.
- **No transport here.** Which transports fit which workloads (memory, throughput, language support) is being measured. Different uses may need different bindings: a large local upload is not a browser read. The contract stays the same across them.
- **No stamping in the node.** Stamping with node-owned keys ties the uploader's identity to the node's overlay and address, and a "stamp this for me" call would only move today's coupling into the contract. Stamp issuance belongs with the caller.
- **Status codes.** `NOT_FOUND` and `UNAVAILABLE` follow bee's current meaning. vertex uses them the other way round today.

## Backwards Compatibility

- **bee:** its HTTP API is unchanged; this contract is additional.
- **vertex:** renames its package (`vertex.swarm.chunk.v1` → `swarm.chunk.v1`).

## Test Cases

1. A CAC and a SOC, validly stamped, upload with a receipt and retrieve unchanged.
2. A wrong address or a wrong declared type is `INVALID`, and nothing is pushed.
3. `HasChunk` never touches the network.

## Open Questions

1. **Stamp re-validation:** must the node re-validate stamps on chunks it receives through this contract, or may it trust its caller?
2. **Bulk forms:** part of the contract, or left entirely to bindings?
3. **Status codes:** does vertex accept bee's meaning of `NOT_FOUND` / `UNAVAILABLE`?

## Copyright

Copyright and related rights waived via [CC0](https://creativecommons.org/publicdomain/zero/1.0/).
