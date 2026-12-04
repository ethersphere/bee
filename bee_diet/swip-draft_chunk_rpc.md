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

A gRPC interface to put chunks into a Swarm node and get chunks out of it.

## Motivation

Programs that build on Swarm (file and manifest libraries, CLIs, apps) need a node only for chunks. bee offers this inside its HTTP API (`/chunks`, `/chunks/stream`); vertex offers a gRPC chunk service, which dipper uses. One interface lets such programs run against any node.

## Specification

Package `swarm.chunk.v1`. Messages and field numbers follow vertex's `chunk.proto`; additions are marked `added`.

```proto
syntax = "proto3";
package swarm.chunk.v1;

service Chunk {
  rpc RetrieveChunk(RetrieveChunkRequest) returns (RetrieveChunkResponse);
  rpc UploadChunk(UploadChunkRequest)     returns (UploadChunkResponse);
  rpc HasChunk(HasChunkRequest)           returns (HasChunkResponse);
  rpc RetrieveChunks(stream RetrieveChunkRequest) returns (stream RetrieveChunkResponse);
  rpc UploadChunks(stream UploadChunkRequest)     returns (stream UploadChunkResponse);
  rpc HasChunks(stream HasChunkRequest)           returns (stream HasChunkResponse);
}

enum ChunkType { CHUNK_TYPE_CONTENT = 0; CHUNK_TYPE_SINGLE_OWNER = 1; }
enum Cache { CACHE_DEFAULT = 0; CACHE_DISABLE = 1; CACHE_ENABLE = 2; }    // added
enum Code {                                                               // added
  CODE_UNSPECIFIED = 0; CODE_NOT_FOUND = 1; CODE_UNAVAILABLE = 2;
  CODE_INVALID = 3; CODE_BUSY = 4; CODE_INTERNAL = 5;
}

message ChunkError { bytes address = 1; string message = 2; Code code = 3; /* added */ }

message RetrieveChunkRequest  { bytes address = 1; Cache cache = 2; /* added */ }
message RetrievedChunk        { bytes address = 1; bytes data = 2; bytes stamp = 3; bytes served_by = 4; }
message RetrieveChunkResponse { oneof result { RetrievedChunk chunk = 1; ChunkError error = 2; } }

message UploadChunkRequest {
  bytes data = 1; bytes stamp = 2; bytes address = 3;
  ChunkType chunk_type = 4;
  bool validate = 5;          // ignored: the node always validates
  bytes batch_id = 6;         // added: node stamping, used when stamp is empty
}
message UploadReceipt       { bytes address = 1; bytes storer = 2; bytes signature = 3; bytes nonce = 4; uint32 storage_radius = 5; }
message UploadChunkResponse { oneof result { UploadReceipt receipt = 1; ChunkError error = 2; } }

message HasChunkRequest  { bytes address = 1; }
message HasChunkResponse { bytes address = 1; bool exists = 2; ChunkError error = 3; /* added */ }
```

**Chunk data.**
- CAC: `span ‖ payload`.
- SOC: `id ‖ signature ‖ span ‖ payload`.

**Retrieve.**
- The node looks locally, then on the network.
- It returns only data that verifies against the address.
- `stamp` and `served_by` are optional.
- `cache` is a hint whether a fetched chunk is kept locally.

**Upload.**
- The data MUST be a valid CAC or SOC for `address`. `CHUNK_TYPE_CONTENT` (0) means the address decides; `CHUNK_TYPE_SINGLE_OWNER` is checked.
- The stamp MUST:
  - decode;
  - recover to the batch owner;
  - fall in the address's bucket;
  - belong to a batch the node knows to be usable.
- There is no trusted mode.
- If `stamp` is empty and `batch_id` is set, a node MAY stamp the chunk itself with a batch it owns; otherwise the upload is `INVALID`.
- The node pushes the chunk and replies once a storer has taken custody. The receipt's `storer` is the overlay recovered from the receipt signature.

**Has.** Local only; never touches the network.

**Streams.**
- One reply per request, in any order, carrying the request's address.
- A client MUST NOT have two requests of the same kind for the same address in flight.
- A failed item is a reply, not the end of the stream.
- The node reads a request only when it can start it, so memory is bounded by its concurrency.

**Errors.**

| code | meaning | client |
|---|---|---|
| `NOT_FOUND` | responsible peers were asked; none had the chunk | may retry later |
| `UNAVAILABLE` | no usable peer, or postage not yet synced | may retry later |
| `INVALID` | bad address, data, type or stamp | must not retry unchanged |
| `BUSY` | over the node's bound | retry with back-off |
| `INTERNAL` | anything else | may retry |

**Exposure.** By default the service listens only on loopback or a Unix socket. Other addresses require an authenticated channel. Node stamping is never offered unauthenticated.

## Rationale

vertex's `chunk.proto` is the only chunk RPC with an independent client (dipper). Keeping its messages and field numbers makes vertex conformant by a package rename. The additions are only what bee's `/chunks/stream` already offers: error codes, a cache hint, node stamping, and a per-item error on `HasChunk`.

`NOT_FOUND` and `UNAVAILABLE` follow bee's current meaning. vertex uses them the other way round today; this needs vertex's agreement.

## Backwards Compatibility

- **bee:** `/chunks` and `/chunks/stream` are unchanged; this is an additional interface.
- **vertex:** renames its package (`vertex.swarm.chunk.v1` → `swarm.chunk.v1`); `validate` stops mattering.

## Test Cases

1. A CAC and a SOC, validly stamped, upload with a receipt and retrieve unchanged.
2. A wrong address, a wrong declared type, or a bad stamp is `INVALID`, and nothing is pushed.
3. `HasChunk` never touches the network.
4. A stream mixing valid and invalid requests gets one reply per request and survives every invalid one.
5. dipper's chunk commands succeed against bee.

## Copyright

Copyright and related rights waived via [CC0](https://creativecommons.org/publicdomain/zero/1.0/).
