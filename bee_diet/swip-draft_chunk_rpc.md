---
SWIP: <to be assigned>
title: Chunk RPC
author: Calin Martinconi (@martinconic), Akrem Chabchoub
discussions-to: <URL>
status: Draft
type: Standards Track
category: Interface
created: 2026-12-04
---

# Chunk RPC

## Simple Summary

An RPC contract to put chunks into a Swarm node and get chunks out of it.

## Abstract

This SWIP defines two operations, `RetrieveChunk` and `UploadChunk`, with their messages, a typed upload receipt and typed errors. It fixes what they mean, not how they are carried: any transport can bind them.

## Motivation

A bee node today carries far more than the protocol. It carries files, manifests, feeds, encryption, access control and stamping, and serves all of it through a large REST API. All of that needs a node only to read and write chunks.

A small chunk contract lets that functionality live outside the node: in another repository, a browser, a wasm module or an app. The node's surface shrinks, the layers above it can be released on their own schedule, and callers can own their stamps and keys. Today stamping with the node's key ties every upload to the node's identity.

## Specification

The contract is described in protobuf. The description fixes the operations, their messages and their meaning. It does not prescribe a transport: gRPC, another RPC framework, file IPC, or a direct in-process call are all valid bindings.

```proto
syntax = "proto3";
package swarm.chunk.v1;

service Chunk {
  rpc RetrieveChunk(RetrieveChunkRequest) returns (RetrieveChunkResponse);
  rpc UploadChunk(UploadChunkRequest)     returns (UploadChunkResponse);
}

enum Code {
  CODE_UNSPECIFIED = 0; CODE_NOT_FOUND = 1; CODE_UNAVAILABLE = 2;
  CODE_INVALID = 3; CODE_BUSY = 4; CODE_INTERNAL = 5;
}

message ChunkError { bytes address = 1; string message = 2; Code code = 3; }

message RetrieveChunkRequest  { bytes address = 1; bool no_cache = 2; }
message RetrievedChunk        { bytes address = 1; bytes data = 2; }
message RetrieveChunkResponse { oneof result { RetrievedChunk chunk = 1; ChunkError error = 2; } }

message UploadChunkRequest  { bytes data = 1; bytes stamp = 2; bytes address = 3; }
message UploadReceipt       { bytes address = 1; bytes storer = 2; bytes signature = 3; bytes nonce = 4; uint32 storage_radius = 5; }
message UploadChunkResponse { oneof result { UploadReceipt receipt = 1; ChunkError error = 2; } }
```

**Chunk data.**
- CAC: `span ‖ payload`.
- SOC: `id ‖ signature ‖ span ‖ payload`.

**Address.** 32 bytes, not all zero; otherwise the operation is `INVALID`.

**RetrieveChunk.**
- The node looks locally, then on the network.
- It returns only data that verifies against the address.
- With `no_cache`, a chunk fetched from the network is not kept locally.

**UploadChunk.**
- The chunk arrives already stamped: stamps are issued by the caller, not by the node.
- The data MUST be a valid CAC or SOC for `address`; the address decides which.
- The node MUST check the stamp before pushing: its signature, its bucket, and a batch the node knows to be usable. A bad stamp or an unusable batch is `INVALID`.
- The upload succeeds only once a storer within its storage radius has taken custody. A receipt from outside that radius is not success: the upload fails.
- The receipt's `storer` is the overlay recovered from the receipt signature. If the node is itself the storer, it signs the receipt with its own key, in the same form.

**Errors.** A failed operation returns a `ChunkError` carrying the address it concerns:

| code | meaning | caller |
|---|---|---|
| `NOT_FOUND` | responsible peers were asked; none had the chunk | may retry later |
| `UNAVAILABLE` | no usable peer, or postage not yet synced | may retry later |
| `INVALID` | bad address, data or stamp, or an unusable batch | must not retry unchanged |
| `BUSY` | the node is over capacity | retry with back-off |
| `INTERNAL` | anything else, including timeouts | may retry |

`CODE_UNSPECIFIED` is treated as `INTERNAL`.

**Bulk forms.** A binding MAY carry many operations at once (streams, batches). If it does, every item keeps the semantics above:
- replies are keyed by address and may arrive in any order;
- a failed item does not end the others.

## Rationale

- **Shape.** The messages follow vertex's chunk service, minus its `HasChunk` method, its chunk type, and the stamp and serving-peer fields on retrieval.
- **Only what is needed.** Nothing needs those through this contract yet; the address already tells a CAC from a SOC. Methods and fields can be added later without breaking anything, while removing them cannot. bee's `HEAD /chunks` needs a local existence check (see Open Questions).
- **No transport here.** Which transports fit which workloads (memory, throughput, language support) is being measured. Different uses may need different bindings: a large local upload is not a browser read. The contract stays the same across them.
- **No stamping in the node.** A "stamp this for me" call would only move today's coupling into the contract. Stamp issuance belongs with the caller.
- **Stamp checked on entry.** In bee, storers check stamps and forwarding nodes don't. Checking on entry gives the caller an immediate `INVALID` instead of a failed push after the chunk has crossed the network. bee already does this for pre-signed stamps on `/chunks/stream`; `POST /chunks` checks only the signature today, so the bucket check is new there.
- **Receipts.** A receipt from outside the storage radius already counts as failure in bee's pusher; the contract says so. Signing a receipt with the node's own key when it stores the chunk keeps every success verifiable in the same way.
- **Status codes.** `NOT_FOUND` and `UNAVAILABLE` follow bee's current meaning.

## Backwards Compatibility

bee's HTTP API is unchanged; this contract is additional.

## Test Cases

1. A CAC and a SOC, validly stamped, upload with a receipt (also when the node itself is the storer) and retrieve unchanged.
2. A wrong address, an all-zero address, a bad stamp, or an expired batch is `INVALID`, and nothing is pushed.
3. An upload that only gets a receipt from outside the storage radius fails.

## Implementation

- **bee:** `/chunks/stream` already implements both operations over WebSocket, without receipts. Returning receipts needs changes in bee:
  - the pusher discards the receipt;
  - pushsync's `Receipt` type has no storage radius;
  - a direct upload whose batch has expired is currently reported as a success.
- **vertex:** has a similar chunk service over gRPC.

## Open Questions

1. **Stamp check on entry:** the group still has to confirm the MUST above.
2. **`HEAD /chunks`:** add a local existence check to this contract later, or keep that route served inside bee?
3. **Node-stamped uploads:** `POST /chunks` with `Swarm-Postage-Batch-Id` is stamped by bee today. Where does stamping happen when `/chunks` is ported?
4. **Tagged uploads:** `POST /chunks` with `Swarm-Tag` is a deferred upload in bee today. Add a deferred mode to this contract later, or keep forwarding those uploads to bee?

## Copyright

Copyright and related rights waived via [CC0](https://creativecommons.org/publicdomain/zero/1.0/).
