---
title: "Bee Diet architecture draft: core, envelope and APIs"
author: Calin Martinconi (@martinconic)
status: Background — not proposed as a SWIP
created: 2026-12-03
---

> **Status: background architecture notes, not a SWIP proposal.** The SWIP for Bee Diet is the much narrower *Chunk RPC* (`swip-draft_chunk_rpc.md`), as agreed in the 2026-12-04 bee diet meeting. This document keeps the wider exploration: core, envelope and APIs, the primitives a full port of bee's API would need, a route-by-route map, migration notes. Its wire details (gRPC, `HasChunk`, node stamping via `batch_id` / `StampChunk`, a `Status` service) predate that decision and differ from the Chunk RPC; read them as exploration, not as the contract.

<!-- Bee Diet task 0.
Rev 10 (2026-12-04): three parts, the nexum way. The core (vertex's role) serves the core node interface over RPC.
The envelope (nectar's role) is the feature code: files, manifests, feeds, access control, messaging, pinning, stamping.
The APIs (dipper's role) are separate programs that use the envelope and talk to the core through RPC; bee's HTTP API
is one of them, and users can use it or build their own. Running an API and the core in one binary stays possible as
packaging (acud's POC). All rev 9.1 fixes kept. Rev 10.1: aligned with the Chunk RPC SWIP, which this one extends: node-stamping shorthand
batch_id = 8 on upload, loopback-or-socket default, relation stated. Earlier revisions in history/. Not submitted. -->

# Bee Diet architecture draft: core, envelope and APIs

## Simple Summary

Split a Swarm node into three parts:
- a **core** that takes part in the network: storage, routing, sync, postage, incentives;
- an **envelope** that holds everything users build on top: files, websites, feeds, access control, messaging, pinning;
- **APIs**: the programs users talk to. bee's HTTP API is one, and anyone can build their own. They use the envelope and talk to the core through RPC.

The core offers a small set of **primitives** through its RPC: chunks in and out, upload tracking, retention, postage, events, keys and status. It knows nothing about files, manifests or HTTP. The envelope builds every feature on those primitives. An API presents the features to its users, whether that is bee's HTTP API (unchanged for bee-js and every existing user), a command-line tool, an app, or something nobody has written yet.

This SWIP fixes the core's side: the line, the primitives that cross it, and the RPC that carries them. The chunk service and status are also specified on their own, as the *Chunk RPC* SWIP; this one extends it without changing anything it defines.

## Motivation

**One codebase, three products.** A bee node is a network participant, a set of data-structure implementations, and an HTTP server: one codebase, one API, one release. Files, manifests, feeds, erasure coding, encryption, access control, tags, pinning and messaging are conventions on top of chunks, not protocol, and the HTTP API is only one way of presenting them. Keeping all of it in the node costs three things:

1. **Availability.** A defect in application or API code is a defect in the node. Bugs in application code have taken down full nodes through an always-exposed API, without touching the protocol.
2. **Coupling.** A new file format, feed scheme or API change needs a node release, and adds review and maintenance surface to the code that most needs to stay small. Feature code written for the HTTP API can't be reused by another program without going through HTTP.
3. **No layer to build on.** Programs and other implementations have nothing narrower than the full HTTP API to target. vertex (Rust) and bee (Go) have each grown their own chunk-level interface, and the two only nearly agree.

**This layering already exists.** The nexum stack is built exactly this way:
- **vertex** is the node. It serves a chunk-level gRPC interface (and FFI and wasm forms of the same code), and nothing that knows about files or manifests.
- **nectar** holds the feature code (file, manifest, feeds, stamp issuance), written against a chunk store interface only.
- **dipper** is one program users run. It links nectar, does files and manifests itself, and talks to vertex over gRPC. Anyone can write another.

Specifying the core's side lets bee move its features and its API out of the node without breaking their users. It also lets any API, ours or anyone's, in any language, run against any conforming core.

## Specification

The key words MUST, MUST NOT, REQUIRED, SHOULD, SHOULD NOT, RECOMMENDED and MAY are to be interpreted as described in RFC 2119.

### 1. Parts

```
  bee-js, dapps          operators            programs, users' own tools
        │ HTTP               │ HTTP                 │ their own surface
        ▼                    ▼                      ▼
  APIs      bee HTTP API (ours, unchanged) · CLIs · apps · anyone's
                │  each API links the envelope
  ENVELOPE  files · manifests · feeds · access control · tags · pinning
            pss/gsoc · stamping            (code, not a service)
                │
                │  core node interface (this SWIP), over RPC:
                │    Chunk · Status · Postage
                │    Retention · Events · Keys
                │  operator interface (companion SWIP)
                ▼
  CORE      keys · p2p · retrieval · push/pull-sync · store
            postage state · accounting · incentives
            listens on: the Swarm network, and its RPC
```

**Core.** The Swarm node proper. It owns:
- the node's keys;
- p2p, topology and discovery;
- retrieval, push-sync and pull-sync;
- the local store (cache, reserve, upload queue, retained collections);
- postage state from the chain;
- accounting and settlement;
- storage incentives.

It serves the **core node interface** (this SWIP) and the **operator interface** (section 9) over RPC, and through no other surface in the end state. It MUST NOT need to interpret any chunk payload above the chunk layer.

**Envelope.** The feature code everything users build on:
- splitting and joining files, erasure coding, encryption;
- manifests and websites, feeds, access control;
- tags and upload bookkeeping, pin bookkeeping;
- messaging (PSS, GSOC) on the client side;
- stamp issuance.

It is code, not a running service: it is linked into each API. It reaches the core **only** through the core node interface. It contains no HTTP, no request handling and no wire format of any user-facing API. Where it needs durable state (tag metadata, pin metadata, issuer counters for batches it owns, its own keys), it takes a storage interface the API provides, never the core's stores.

**APIs.** Programs that present the envelope's features to users. An API:
- decodes its users' requests, calls the envelope, and encodes the responses;
- provides the envelope's storage;
- connects to the core through the RPC.

It contains no feature logic of its own. **bee's HTTP API** (`openapi/Swarm.yaml`, consumed by bee-js) is the API this project ships, and it keeps every route at its current address. A command-line tool, an app, a service, or an API in another language are equally valid. Users can run ours or build their own.

**Shared types.** Chunk types, BMT, stamp and batch types, crypto, and the interface definitions are used by all three parts and carry no state.

### 2. The contract

The core serves **primitives, never features**:
- A chunk it returns **is the chunk at that address**.
- A chunk it accepts **is valid and validly stamped**.
- **Nothing it holds is shaped by an envelope's data structures.**

An API, and the envelope inside it, may be replaced, upgraded, restarted or run elsewhere without touching the core's state. The only exceptions are what it explicitly asked the core to keep: retained collections (section 5.4) and deferred uploads (section 5.1).

### 3. Deployment

**Default: separate processes.** The core runs as its own process and serves the RPC. Each API runs as its own process and connects to it, on the same machine over a Unix domain socket, or remotely over an authenticated channel. An API crash, leak or memory exhaustion cannot stop the node.

**Option: one binary (packaging).** An API MAY link the core and run it in its own process, calling the same interface as native calls instead of over the RPC. This is what acud's embedding POC does. It saves the serialization cost and gives operators a single binary, but gives up fault isolation: API and core then share a heap.

The interface MUST behave the same either way: same operations, same validation, capabilities and errors. An API built for one packaging runs in the other without change. That holds for the envelope too, because it sees only the interface.

| packaging | how | buys | costs |
|---|---|---|---|
| **separate processes** (default) | core serves RPC on a Unix socket; APIs connect | fault isolation; independent restarts and upgrades; any language | about 2× per-chunk CPU at the boundary (in-memory measurement; end-to-end pending) |
| **one binary** (option) | an API links the core and calls it in process | no boundary cost; one binary to run | API and core share a heap and a process |

### 4. Services and capabilities

| service | purpose | bootnode | light | full |
|---|---|---|---|---|
| **Chunk** | retrieve, has, cache, upload chunks | — | REQUIRED | REQUIRED |
| **Status** | mode, readiness, capabilities | REQUIRED | REQUIRED | REQUIRED |
| **Postage** | batch facts; stamping with node-owned batches | — | REQUIRED (read); MAY (stamp) | REQUIRED (read); MAY (stamp) |
| **Retention** | keep chunk collections from eviction | — | MAY | REQUIRED |
| **Events** | upload outcomes; chunks delivered to this node | — | REQUIRED (outcomes) | REQUIRED |
| **Keys** | key agreement with the node key | — | MAY | MAY |

A core MUST NOT offer a service its mode can't back. `Status` lists exactly what is offered, as capability names:
- the services: `chunk`, `postage`, `retention`, `events`;
- the restricted extras: `postage.stamp`, `events.content`, `keys.agree`.

A client that needs something missing MUST NOT fall back silently.

"Client" below means whatever calls the core: in practice, an API through its envelope.

### 5. Primitives

Common rules for all operations are in section 6. Terms:
- **address:** 32 bytes.
- **chunk data:**
  - CAC: `span(8, LE) ‖ payload(1..4096)`; address = BMT hash.
  - SOC: `id(32) ‖ signature(65) ‖ span(8) ‖ payload(1..4096)`; address = `keccak256(id ‖ owner)`.
- **stamp:** 113 bytes, `batch_id(32) ‖ index(8) ‖ timestamp(8) ‖ signature(65)`.
- **identity** of a chunk:
  - for a CAC, its address;
  - for a SOC, `keccak256(address ‖ wrapped chunk address)`.

  Two payloads under one SOC address have different identities.

#### 5.1 Chunk

**`RetrieveChunk(address, cache, source) → chunk`**
- **Source:**
  - `ANY` looks locally, then on the network;
  - `LOCAL` never leaves the node (reading back content just uploaded, integrity checks);
  - `NETWORK` skips the local store (checking that content is retrievable from the network).
- **Verification:** the core MUST verify the data against the address before returning it; clients need not verify again.
- **Response:** MAY carry `served_by` (the delivering peer's overlay) and the chunk's `stamp`.
- **`cache`** (`DEFAULT`, `DISABLE`, `ENABLE`): a hint whether a network-fetched chunk is kept locally.

**`HasChunk(address) → bool`**
- Local only; MUST NOT touch the network. A core without local storage answers `false`.

**`CacheChunk(address, data)`**
- Puts a chunk into the core's cache: no stamp, no push, evictable like any cached chunk.
- The core MUST validate `data` against `address`.
- Used by an envelope that reconstructs chunks (erasure decoding, joins), so later reads are served locally.

**`UploadChunk(address, data, stamp, type, mode, ref) → receipt`**

Validation. The core MUST:
1. accept `data` only if it is a valid CAC or SOC for `address`.
   - If `type` is unset, the address decides the type.
   - If `type` is set, the data MUST validate as that type, or the upload is `INVALID`.
   - New types are added per SWIP-26 (strictly typed chunks).
2. accept the stamp only if:
   - it decodes;
   - its signature recovers to the batch owner over this address, batch, index and timestamp;
   - its index is in this address's bucket and within the batch depth.
3. when its postage state is synced, accept the stamp only if the batch is known and usable (`INVALID` otherwise). A core not yet synced answers `UNAVAILABLE`.

There is no trusted mode.

Modes:
- **`DIRECT`** (default): push now; reply once a storer has taken custody, with a receipt. The receipt's `storer` is the overlay **recovered from the receipt signature**, not the relaying peer. A core that is itself the storer leaves the receipt fields empty.
- **`DEFERRED`**: persist the chunk in the core's upload queue and reply once it is durable. The core pushes it later, also across restarts, and reports the outcome on `Events` tagged with the client's opaque `ref`.

Further rules:
- **Idempotent:** a repeat upload of a chunk still in flight MAY be answered when that push completes, or at once.
- **No push deadline:** the core sets none of its own, and MAY finish a push whose client has gone.

#### 5.2 Status

**`GetStatus() → { mode, overlay, ready, postage_synced, storage_radius, capabilities[], version }`**
- `ready` is the core's own readiness. APIs reflect it in their health endpoints; bee's HTTP API answers 503 while the core is not ready, as today.

#### 5.3 Postage

**`GetBatch(batch_id)` and `ListBatches(owned_only) → { id, owner, depth, bucket_depth, immutable, usable, value }`**
- Chain-derived batch facts, so an envelope can issue stamps itself and check usability.

**`StampChunk(batch_id, address, data) → stamp`** (capability `postage.stamp`)
- For batches **owned by the node key** only.
- The core computes the chunk's identity from `address` and `data`.
- For an identity already stamped on this batch it MUST reuse that index with a newer timestamp, as bee's stamper does today. Otherwise it assigns a new index in the address's bucket from its issuer state.
- Two different identities MUST NOT receive the same index on the same batch.
- Upload stays a single path: stamp first, then `UploadChunk`. An `UploadChunk` with an empty `stamp` and a `batch_id` is shorthand for exactly that (as in the Chunk RPC SWIP).

#### 5.4 Retention

**`Retain(collection, items…)`** (stream)
- The core keeps the given chunks out of eviction until the collection is released.
- `collection` is a 32-byte identifier chosen by the client; for bee it is the pinned root reference.
- Each item is either:
  - **a chunk** (address and data), which the core validates and stores (used on upload, so nothing races eviction); or
  - **an address alone.** The core retains it if held locally, retrieves it otherwise (used to pin existing content without moving it through the API).
- Each item is answered (`NOT_FOUND` / `UNAVAILABLE` if an address can't be obtained). No stamp is needed: retention is local.

**`Release(collection)`, `ListCollections() → collection ids`, `HasCollection(collection)`**

Retained collections MUST survive restarts and MUST NOT count towards the reserve.

#### 5.5 Events

**`Subscribe(filter) → stream of events`**
- **`upload` events:** `{ address, ref, outcome: SEEN | SENT | STORED | SYNCED | FAILED, receipt }` for `DEFERRED` uploads.
  - `SEEN` means the chunk was already in the upload queue under the same batch (bee's tag `Seen` count).
  - The core MUST keep undelivered outcomes across restarts until a subscriber has received them, up to a bound it advertises in `Status`. (?)
- **`delivered` events:** `{ address, data, stamp }` for valid chunks the node accepts through push-sync, best effort while subscribed. The filter is either:
  - an address set (single-owner chunk subscriptions); or
  - content-addressed chunks only (message delivery; capability `events.content`).

Slow subscribers are disconnected, not buffered without bound.

#### 5.6 Keys

**`Agree(public_key) → shared_secret`** (capability `keys.agree`)
- ECDH between the node key and a secp256k1 public key; returns the x coordinate.
- Exists so that content already encrypted to the node key (bee access control) stays readable.
- Offered only in process or on a local, owner-only channel, never remotely.

Keys that exist only for envelope features (bee's PSS key) belong to the API that runs the envelope, not the core.

### 6. Common rules

**Streams.** Every operation that can come in volume has a stream form. Its rules:
1. **One reply per request**, in any order, each carrying the request's address (or collection), as received, even when malformed.
2. **No duplicates:** a client MUST NOT have two requests of the same operation for the same address in flight on one stream.
3. **A failed item is a reply, not an ending.**
4. **Pull, don't queue:** a request is read only when it can be started, or answered `BUSY`. Memory per stream is bounded by concurrency, never by what the client sends.
5. **Uploads must not hold up retrievals.**

**Errors.** A failed item carries `{ address, code, message }`:

| code | meaning | client |
|---|---|---|
| `NOT_FOUND` | responsible peers were asked (or the core is responsible) and none had the chunk; absence is not proven | MAY retry, bounded |
| `UNAVAILABLE` | the attempt could not complete: no usable peer, reachable peers failed for reasons other than a miss, or postage not yet synced | MAY retry, bounded |
| `INVALID` | malformed input, address or type mismatch, invalid stamp, unknown or unusable batch, missing capability | MUST NOT retry unchanged |
| `BUSY` | over a bound | retry with back-off |
| `INTERNAL` | anything else | MAY retry |

`message` is for humans: never parsed, never carrying internal state. `UNSPECIFIED` is treated as `INTERNAL`.

**Resource bounds** (policy; values RECOMMENDED):

| bound | answer | recommended |
|---|---|---|
| one request frame | `INVALID` / call rejected | 8 KiB per chunk item |
| uploads in flight per stream | stop reading | 32 |
| retrievals in flight per stream | stop reading | scale with connected peers, cap 1024 |
| queued requests per stream (WebSocket) | `BUSY` | 1024 |
| event backlog per subscriber | disconnect | implementation-defined, advertised |
| reply write to a slow reader | reset | minutes |

### 7. Security

- **Where the core listens.** On the Swarm network, and on its RPC endpoint, nowhere else.
  - The RPC listens by default only on loopback or on a Unix domain socket with owner-only permissions.
  - Any other address requires an authenticated channel (mutual TLS or equivalent).
  - Users never reach the core directly: they reach an API.
- **Restricted capabilities.**
  - `postage.stamp` (spends the node's batches), `retention` (consumes its storage) and `events.content` (exposes everything it receives) are offered only in process, on the local socket, or on an authenticated channel.
  - `keys.agree` is offered only in process or on the local socket, never remotely.
- **Untrusted input.** The core validates every call (section 5) and bounds its work (section 6), whoever the caller is. It does not trust the APIs connected to it: faulty envelope code must not be able to put invalid or unpaid chunks into the reserve.
- **Hardening APIs.** An API parses untrusted input (manifests, tries, joiner trees, headers) through the envelope, so:
  - every goroutine it starts runs under panic recovery;
  - per-request work is bounded: walk depth and fan-out, bytes read, time;
  - process memory is limited (`GOMEMLIMIT`).

  In separate processes, a failure here stops the API, not the node. In one binary, these measures are the only protection.
- **No raw state.** The RPC exposes no key/value store, keys, or database access. Anything new gets a primitive, in a SWIP.
- **Exposure.** `HasChunk`, `served_by` and delivered events reveal local holdings and peers. APIs offer them to users only where bee's API already did.
- **Operator routes.** When an API serves operator routes, they MUST NOT become reachable more widely than they are today.

### 8. RPC

The core serves its interface over gRPC. Every RPC operation is one core operation; an in-process caller (one binary) calls the same operations natively.

#### 8.1 Chunk service, `swarm.chunk.v1`

Messages and field numbers are those of vertex `chunk.proto` (`vertex.swarm.chunk.v1`); additions are marked. vertex conforms by renaming its package, and dipper can drive any conforming core.

```proto
syntax = "proto3";
package swarm.chunk.v1;

service Chunk {
  rpc RetrieveChunk(RetrieveChunkRequest) returns (RetrieveChunkResponse);
  rpc HasChunk(HasChunkRequest)           returns (HasChunkResponse);
  rpc UploadChunk(UploadChunkRequest)     returns (UploadChunkResponse);
  rpc RetrieveChunks(stream RetrieveChunkRequest) returns (stream RetrieveChunkResponse);
  rpc HasChunks(stream HasChunkRequest)           returns (stream HasChunkResponse);
  rpc UploadChunks(stream UploadChunkRequest)     returns (stream UploadChunkResponse);
  rpc CacheChunks(stream CacheChunkRequest)       returns (stream CacheChunkResponse);   // added
}

// 0 means "infer from the address" (vertex's CONTENT keeps its number); a set type is checked; new types per SWIP-26.
enum ChunkType { CHUNK_TYPE_CONTENT = 0; CHUNK_TYPE_SINGLE_OWNER = 1; }

enum Code {                                   // added
  CODE_UNSPECIFIED = 0; CODE_NOT_FOUND = 1; CODE_UNAVAILABLE = 2;
  CODE_INVALID = 3; CODE_BUSY = 4; CODE_INTERNAL = 5;
}
message ChunkError { bytes address = 1; string message = 2; Code code = 3; /* added */ }

enum Cache  { CACHE_DEFAULT = 0; CACHE_DISABLE = 1; CACHE_ENABLE = 2; }   // added
enum Source { SOURCE_ANY = 0; SOURCE_NETWORK = 1; SOURCE_LOCAL = 2; }    // added
enum Mode   { MODE_DIRECT = 0; MODE_DEFERRED = 1; }                       // added

message RetrieveChunkRequest { bytes address = 1; Cache cache = 2; Source source = 3; }
message RetrievedChunk { bytes address = 1; bytes data = 2; bytes stamp = 3; bytes served_by = 4; }
message RetrieveChunkResponse { oneof result { RetrievedChunk chunk = 1; ChunkError error = 2; } }

message HasChunkRequest  { bytes address = 1; }
message HasChunkResponse { bytes address = 1; bool exists = 2; ChunkError error = 3; /* added */ }

message CacheChunkRequest  { bytes address = 1; bytes data = 2; }        // added
message CacheChunkResponse { bytes address = 1; ChunkError error = 2; }  // added

message UploadChunkRequest {
  bytes data = 1; bytes stamp = 2; bytes address = 3;
  ChunkType chunk_type = 4;   // a SINGLE_OWNER declaration is checked; 0 is inferred
  bool validate = 5;          // ignored: the core always validates
  Mode mode = 6;              // added
  uint64 ref = 7;             // added: opaque, echoed on Events for DEFERRED
  bytes batch_id = 8;         // added: node stamping shorthand (postage.stamp), used when stamp is empty
}
message UploadReceipt { bytes address = 1; bytes storer = 2; bytes signature = 3; bytes nonce = 4; uint32 storage_radius = 5; }
message UploadChunkResponse { oneof result { UploadReceipt receipt = 1; ChunkError error = 2; } }

// WebSocket form (served by APIs to browsers): one stream multiplexing the operations.
message Request  { oneof body { RetrieveChunkRequest retrieve = 1; UploadChunkRequest upload = 2; HasChunkRequest has = 3; } }
message Response { oneof body { RetrieveChunkResponse retrieve = 1; UploadChunkResponse upload = 2; HasChunkResponse has = 3; } }
```

#### 8.2 Other services, `swarm.core.v1`

```proto
syntax = "proto3";
package swarm.core.v1;
import "swarm/chunk/v1/chunk.proto";

enum NodeMode { NODE_MODE_UNSPECIFIED = 0; NODE_MODE_BOOTNODE = 1; NODE_MODE_LIGHT = 2; NODE_MODE_FULL = 3; }

service Status { rpc GetStatus(GetStatusRequest) returns (GetStatusResponse); }
message GetStatusRequest {}
message GetStatusResponse {
  NodeMode mode = 1; bytes overlay = 2; bool ready = 3; bool postage_synced = 4;
  uint32 storage_radius = 5; repeated string capabilities = 6; string version = 7;
  uint64 event_backlog_bound = 8;
}

service Postage {
  rpc GetBatch(GetBatchRequest) returns (GetBatchResponse);
  rpc ListBatches(ListBatchesRequest) returns (stream Batch);
  rpc StampChunk(StampChunkRequest) returns (StampChunkResponse);              // postage.stamp
  rpc StampChunks(stream StampChunkRequest) returns (stream StampChunkResponse);
}
message Batch {
  bytes id = 1; bytes owner = 2; uint32 depth = 3; uint32 bucket_depth = 4;
  bool immutable = 5; bool usable = 6; bytes value = 7; // big-endian, per-chunk balance
}
message GetBatchRequest  { bytes id = 1; }
message GetBatchResponse { oneof result { Batch batch = 1; swarm.chunk.v1.ChunkError error = 2; } }
message ListBatchesRequest { bool owned_only = 1; }
message StampChunkRequest  { bytes batch_id = 1; bytes address = 2; bytes data = 3; } // data: for the identity
message StampChunkResponse { bytes address = 1; bytes stamp = 2; swarm.chunk.v1.ChunkError error = 3; }

service Retention {
  rpc Retain(stream RetainRequest) returns (stream RetainResponse);
  rpc Release(CollectionRef) returns (ReleaseResponse);
  rpc ListCollections(ListCollectionsRequest) returns (stream CollectionInfo);
  rpc HasCollection(CollectionRef) returns (HasCollectionResponse);
}
message RetainRequest  { bytes collection = 1; bytes address = 2; bytes data = 3; } // data empty: retain by address
message RetainResponse { bytes collection = 1; bytes address = 2; swarm.chunk.v1.ChunkError error = 3; }
message CollectionRef  { bytes collection = 1; }
message ReleaseResponse { swarm.chunk.v1.ChunkError error = 1; }
message ListCollectionsRequest {}
message CollectionInfo { bytes collection = 1; uint64 chunks = 2; }
message HasCollectionResponse { bool exists = 1; }

service Events { rpc Subscribe(SubscribeRequest) returns (stream Event); }
message SubscribeRequest {
  bool upload_outcomes = 1;
  repeated bytes delivered_addresses = 2;   // single-owner chunk subscriptions
  bool delivered_content = 3;               // every content-addressed chunk delivered; events.content
}
enum Outcome { OUTCOME_UNSPECIFIED = 0; OUTCOME_SENT = 1; OUTCOME_STORED = 2; OUTCOME_SYNCED = 3; OUTCOME_FAILED = 4; OUTCOME_SEEN = 5; }
message UploadOutcome { bytes address = 1; uint64 ref = 2; Outcome outcome = 3; swarm.chunk.v1.UploadReceipt receipt = 4; }
message Delivered     { bytes address = 1; bytes data = 2; bytes stamp = 3; }
message Event { oneof kind { UploadOutcome upload = 1; Delivered delivered = 2; } }

service Keys { rpc Agree(AgreeRequest) returns (AgreeResponse); }            // keys.agree; local only
message AgreeRequest  { bytes public_key = 1; }                              // 33 or 65 bytes, secp256k1
message AgreeResponse { bytes secret = 1; swarm.chunk.v1.ChunkError error = 2; }
```

#### 8.3 Transport rules

- **gRPC:**
  - Only the services the core's mode supports are registered, all visible through server reflection and the standard health service.
  - Item outcomes travel in messages; gRPC status codes are for transport and stream failures only.
  - Trace context MAY travel as W3C `traceparent` metadata.
- **WebSocket:** not served by the core. An API that offers chunks to browsers (bee's HTTP API does, on `/chunks/stream`) serves the `Chunk` operations as subprotocol `swarm-chunk-v1`: one `Request`/`Response` per binary message, ping/pong keepalive. A client that offered the subprotocol and didn't get it selected MUST NOT send requests.

**Versioning.** Changes within `v1` are additive only, field numbers are never reused, and unknown fields are ignored. A change of meaning is `v2`. Implementations SHOULD run a protobuf breaking-change check in CI against the published schemas. An API checks the core's version and capabilities through `Status` when it connects.

### 9. Operator interface

Functions that act with the node's identity or money belong to the core:
- peers and topology, accounting and settlement;
- wallet and chequebook, staking;
- batch purchase, top-up and dilution;
- reserve and redistribution state, logging and profiling.

The core serves them through a typed **operator interface** over the same RPC: local or authenticated only, specified in a companion SWIP. bee's HTTP API maps today's operator routes, at today's addresses, onto it.

APIs also need the core's cross-cutting operator state to keep today's routes working:
- the core's metrics, for `/metrics`;
- profiles, for `/debug/pprof` (process-wide in one binary);
- the core's logger registry, for `/loggers`;
- trace context across the boundary (`traceparent` over RPC, `context` in process).

**End state: the core serves only RPC, no HTTP.** Until the operator interface exists, the core MAY keep serving its operator routes over HTTP, and bee's HTTP API forwards them unchanged:
- **one binary:** by mounting the core's operator handler;
- **separate processes:** through a restricted reverse proxy on the local socket.

### 10. Inside the envelope (informative)

The nexum layout is RECOMMENDED:
- **Feature code takes only the core interfaces it needs.** That is the Go interface of section 8, satisfied either by the core itself (one binary) or by an RPC client (separate processes). The same envelope code therefore runs unchanged in both packagings and in every API: this is the dipper pattern.
- **Tiered modules:** each depends only on its own tier and below, as in nectar.
- **APIs stay thin:** HTTP handlers, CLI commands and app bindings decode, call the envelope, and encode.

Shared types (chunks, BMT, stamps, crypto, the interface definitions) live in a module all three parts import.

### 11. Migration (bee)

Each step keeps the HTTP API byte-compatible at its current address. Each step is accepted only when the OpenAPI conformance checks and the beekeeper suite pass against what operators run.

| step | core | bee HTTP API (and the envelope inside it) |
|---|---|---|
| 0 | embedding hooks (`cmd.NewCommand`, `WithPostNodeStart`), as in acud's POC; serves everything, as today | a separate repository (POC module `github.com/ethersphere/envelope`), running in the same binary on its own address: proves the wiring |
| 1 | serves the RPC: `Chunk`, `Status` | takes over bee's address; mounts the core's router (pure pass-through); serves `/chunks`, `/chunks/stream`, `/soc` GET, health, readiness itself |
| 2a | adds `CacheChunk`, `SOURCE_LOCAL` / `SOURCE_NETWORK` | download paths: `GET /bytes`, `/bzz`, `/feeds`, `/soc`, `GET /stewardship` |
| 2b | adds `Postage`, `Retention`, `Events` (upload outcomes) | upload paths: `POST /chunks`, `/bytes`, `/bzz`, `/soc`, `/feeds`, `/tags`, `/pins`, `/envelope`, `PUT /stewardship` |
| 3 | adds `Events` (delivered), `Keys` | `/pss`, `/gsoc`, `/grantee` and ACT headers |
| 4 | stops serving user routes | every user route; forwards operator routes |
| 5 | operator interface (companion SWIP); **serves only RPC** | every route, user and operator |

**Packaging along the way.**
- Up to step 4, bee ships as one binary (the API linking the core), so operators see no change.
- From the step where separate processes pass the benchmark gate, bee also ships the separate packaging: a core binary and an API binary.
- Which packaging is the default is decided by that gate. (?)

**Why 2a before 2b.** Downloads carry no state and are the bulk of traffic, so they prove the boundary under load before anything that writes.

**Benchmark gate.** Before 2b, measure end-to-end upload and download of a 100 MB file against a real network:
- bee HTTP API in one binary vs today's monolith: must be within noise;
- bee HTTP API as a separate process over the Unix socket: decides the default packaging.

**Chunk stream.**
- Step 1 adds `swarm-chunk-v1` beside `bee-chunk-stream-v1` on `/chunks/stream`.
- `bee-chunk-stream-v1` is deprecated in the release after step 2b and removed two releases later.
- bee-js negotiates the new subprotocol first.

**Keeping the lines.** The boundaries are enforced by structure, not review. From step 1, CI SHOULD run `endpoint-graph` (or an import-rule linter) with three checks:
1. envelope and API code reach a core package only through the interface;
2. envelope code imports no HTTP, gRPC or WebSocket package;
3. from step 5, the core imports no HTTP package.

## Rationale

**Three parts, because each changes for a different reason.**
- The core changes when the protocol does.
- The envelope changes when data conventions do: a file format, a feed scheme, an encryption mode.
- An API changes when its users' needs do: an API version, a CLI, an app.

With the API as its own part, users are not limited to ours. Anyone can run bee's HTTP API, build a different one on the same envelope, or write one in another language against the RPC. This is the nexum arrangement:
- vertex is the core and serves gRPC;
- nectar is the envelope;
- dipper is one API among any number.

**The core serves the RPC.** APIs live outside the core, so the core is what they connect to. vertex likewise serves its gRPC from the node: its RPC code is a separate crate (`vertex-swarm-rpc`) over the node's traits, running in the node's process. The core still serves no HTTP and no feature-level API. Its whole external surface is the Swarm network plus a typed, local-by-default RPC.

**Separate processes by default; one binary as packaging.** The separate-process default is what delivers the availability motivation: an API's crash or memory blow-up cannot stop the node. One binary remains available, as acud's embedding POC shows, for operators who want a single process and for performance. Because the envelope sees the same interface either way, this is a packaging decision, not an architectural one. It is taken by measurement (section 11).

Bee Diet measurements (in-memory gRPC, 4 KB chunks, push stubbed) put a gRPC hop at about 15 µs per chunk against 7 µs direct. That's small next to a network push, but real, which is why the gate is end-to-end.

**Primitives, not features.** The core offers what only a node can do: talk to the network, keep data, read the chain, sign with its key. Every feature is a composition of those. Appendix A shows the six services cover bee's entire user API.

The alternative is a service per feature (upload sessions, tags, pins, PSS, GSOC, stewardship, access control). It freezes one implementation's internals into a public contract, multiplies the state a client can leave in the core, and still leaves feature code in the core. vertex offers chunk, node and reserve services and nothing feature-shaped.

**The primitive set was checked against bee's actual dependencies.** The Bee Diet research (`bee_diet/research-summary.md`) contributes three things:
- **a package classification** into essential, shared and envelope, which section 1 follows;
- **a method:** cut by the method each handler actually calls, not by package, because `pkg/api` imports nearly everything;
- **a tool**, `endpoint-graph`, that traces every route's calls.

Its merged graph of bee's 37 user routes shows about fifty distinct core call sites. All of them collapse onto the six services. It also exposed three needs that an API-level reading misses:
- read paths *write* recovered chunks back into the cache (15 routes) → `CacheChunk`;
- uploads read back what they just wrote, locally only → `SOURCE_LOCAL`;
- tags live in the storer's own index store → envelope-owned state.

**RPC: vertex's shape, kept.** vertex `chunk.proto` is the only chunk RPC with an independent client in use. Keeping its messages and field numbers makes vertex conformant by a rename and lets dipper drive a bee core. The chunk service and status are specified on their own in the Chunk RPC SWIP; this SWIP's additions (fields 3, 6, 7 and the services beyond `Chunk` and `Status`) are exactly the ones that SWIP reserves. Additions are limited to what bee's API needs:
- error codes, so a client can tell retryable from final;
- cache and source hints (`Swarm-Cache`, stewardship, local read-back);
- `CacheChunk`, for chunks the envelope reconstructs;
- deferred mode (`Swarm-Deferred-Upload`);
- a per-item error on `HasChunk`.

**Stamping is the envelope's job, with one exception.** Issuing a stamp is a client concern (nectar's issuer is for clients; the node only verifies). Issuer counters can even live in the batch itself (nectar SBU1), so an envelope with its own key needs nothing from the core except batch facts.

Bee's existing batches, though, are owned by the node key. So `StampChunk` lets the core stamp for them, and uploads stay a single path: stamp first, then upload. It reuses the index for an identity already stamped on the batch, as bee's stamper does, so re-uploads and feed updates don't spend new slots. Identity, not address, separates different payloads under one SOC address.

**Chunk types.** Today the address alone tells CAC from SOC, so an unset type is inferred. A declared type is checked, so a client's intent can't be silently reinterpreted. Further types are left to SWIP-26 (by vertex's author) rather than closed off here.

**Validation is not optional.** Trust belongs to the side that can check, declared once, not chosen per request. vertex's per-request `validate` flag (documented as "trusted by default", enforced by default) is the ambiguity this removes. Bee already fully verifies every pre-signed stamp on `/chunks/stream`, so the cost is known and small.

**Retention by data or by address.** By data avoids racing eviction right after an upload. By address avoids moving every chunk through the API when pinning content the core may already hold.

**Deferred outcomes are durable.** Tags report whether uploaded content reached the network. Losing outcomes across a restart would make that report wrong.

**Keys stay in the core.** Only node-key operations that existing data depends on cross the line (`StampChunk`, `Agree`), and `Agree` never leaves the machine. Keys only the envelope needs (PSS) move to the API that runs it.

**NOT_FOUND vs UNAVAILABLE.** Swarm cannot prove absence, so both are retryable. They differ in what the core learned. Today bee and vertex use them the other way round; this mapping is proposed for both, pending vertex's agreement:

| situation | bee `/chunks/stream` | vertex | this SWIP |
|---|---|---|---|
| responsible peers asked, none had it | `NOT_FOUND` | `UNAVAILABLE` (retrieval exhausted) | `NOT_FOUND` |
| no usable peer to ask | `UNAVAILABLE` | `NOT_FOUND` (no storer) | `UNAVAILABLE` |
| reachable peers failed (timeout, accounting) | `ERROR` / `UNAVAILABLE` | `UNAVAILABLE` | `UNAVAILABLE` |

**Naming.** "Envelope" is the Bee Diet name for the feature code. It is unrelated to bee's existing `/envelope/{address}` endpoint (postage envelopes), which becomes an ordinary route of bee's HTTP API, and to nectar's `nectar-envelope` crate (sealed messages).

## Backwards compatibility

- **Network protocols, chunk and stamp formats, keys, data directory:** unchanged.
- **HTTP API, user and operator routes:** unchanged, at the same addresses, at every migration step (section 11).
- **Packaging:** bee keeps shipping one binary until the separate packaging has passed its gate; afterwards both are offered.
- **`/chunks/stream`:** keeps `bee-chunk-stream-v1` for a deprecation window (section 11); `swarm-chunk-v1` is negotiated beside it.
- **vertex and dipper:**
  - a package rename (`vertex.swarm.chunk.v1` → `swarm.chunk.v1`);
  - `validate` stops mattering;
  - `chunk_type = CONTENT` keeps meaning "content or inferred";
  - the NOT_FOUND / UNAVAILABLE mapping changes as tabled in the rationale, pending vertex's agreement.
- **Tags:** bee keeps tags inside its storer today. At step 2b, existing tags move into the API's own storage once, at first start, so tag IDs and counters stay valid. (?)

## Conformance (definition of done)

**Core** (through its RPC, and natively in one binary):

1. **Valid uploads.** A CAC (1-byte and 4096-byte payload) and a SOC, validly stamped, upload `DIRECT` with a receipt carrying their address, and `DEFERRED` with outcomes on `Events` carrying the `ref`.
2. **Bad uploads.** Each of these is `INVALID` and nothing is pushed:
   - an address mismatch;
   - a declared `SINGLE_OWNER` on content data;
   - a stamp of the wrong length, with a bad signature, or with an index outside its bucket.

   A synced core answers an unknown batch `INVALID`, an unsynced core `UNAVAILABLE`. `validate=false` changes nothing.
3. **Retrieve, has and cache.**
   - Retrieve returns only verified data.
   - `SOURCE_NETWORK` never answers from the local store; `SOURCE_LOCAL` and `HasChunk` never touch the network.
   - `CacheChunk` rejects data that doesn't match its address; a cached chunk is then served by `SOURCE_LOCAL`.
4. **Postage.**
   - `StampChunk` produces a stamp that `UploadChunk` accepts.
   - Stamping the same identity twice yields the same index with a newer timestamp; two identities never share an index.
   - A batch the node key doesn't own is `INVALID`.
5. **Retention.**
   - Retained chunks survive cache pressure and restart until released, and don't count towards the reserve.
   - Retain by address works for held and for missing chunks.
6. **Events.** Deferred outcomes undelivered at shutdown are delivered after restart. A slow subscriber is disconnected, and memory stays bounded.
7. **Streams and bounds.** One reply per request, out of order, each with its address. The stream survives invalid items. Memory plateaus under a flood.
8. **Capabilities.** A bootnode offers `Status` only. A light node answers `HasChunk` without error. `Status` lists exactly what is registered.
9. **Exposure.**
   - By default the RPC listens only on loopback or an owner-only Unix socket.
   - `postage.stamp`, `retention` and `events.content` are refused on an unauthenticated remote channel.
   - `keys.agree` is refused on any remote channel.
10. **Interop.** dipper's chunk and mantaray commands succeed against a bee core. The `Chunk` suite passes against vertex.

**Bee migration:**

11. At every step of section 11, the OpenAPI conformance checks and the beekeeper suite pass against what operators run. Once offered, the separate packaging also passes them.

## Out of scope (deliberately)

- **The operator interface** (section 9): a companion SWIP.
- **New user features**, and changes to the HTTP API.
- **The APIs' own interfaces.** bee's HTTP API is specified by `Swarm.yaml`; other APIs define their own.
- **Feature-level RPC** (files, manifests, feeds): features run in the envelope inside each API, not in the core.
- **Node and reserve introspection beyond `Status`:** vertex's `Node` and `Reserve` services are candidates for the operator SWIP.
- **How the envelope is organized inside** (section 10 is a recommendation only).
- **The authentication mechanism itself.**

Each extends this interface without changing it.

## Open questions

1. **Event durability:** is "keep undelivered upload outcomes until received, up to an advertised bound" right, or should the envelope own durability by polling per `ref`?
2. **Delivered events for message delivery:** stream every content-addressed chunk to the API (simple; heavy across processes), or let the API register a filter the core runs (cheaper, but puts envelope logic in the core)?
3. **Node stamping:** permanent, or until existing node-owned batches expire? This decides whether the core keeps issuer state at all.
4. **`Agree`:** keep the node key for ACT forever, or migrate ACT to an envelope key with a re-encryption path?
5. **Status codes:** do bee and vertex accept the NOT_FOUND / UNAVAILABLE mapping?
6. **Remote floor:** mutual TLS, or any authenticated channel?
7. **Default packaging:** separate processes or one binary for bee's releases, decided by the benchmark gate?
8. **Tag migration:** move existing storer tags into the API's storage once, or let them drain and start fresh?
9. **Typed chunks:** confirm the `chunk_type` rule with SWIP-26's author (also vertex's author), together with the package rename and status codes.
10. **First version's scope:** should the first merged version of this SWIP contain only `Chunk` and `Status` (what migration step 1 needs), with `Postage`, `Retention`, `Events` and `Keys` added in later revisions as the migration reaches them?

## Appendix A (informative): bee's HTTP API on the core primitives

| bee route / header | bee HTTP API, through the envelope | core primitives |
|---|---|---|
| `GET /chunks/{a}`, `/chunks/stream` | serve chunks | Chunk |
| `HEAD /chunks/{a}` | local presence | Chunk (`HasChunk`) |
| `POST /chunks`, `/chunks/stream` put | stamp (if batch id), upload | Postage (`StampChunk`), Chunk (`UploadChunk`) |
| `POST /bytes`, `POST /bzz` (`Swarm-Deferred-Upload`, `Swarm-Encrypt`, `Swarm-Redundancy-Level`) | split, encrypt, erasure-code, build manifests (reading back what was just written), stamp, upload, count tags | Postage, Chunk (`DIRECT` / `DEFERRED`, `SOURCE_LOCAL`), Events (outcomes) |
| `GET /bytes`, `GET /bzz`, `GET /feeds`, `GET /soc` (`Swarm-Cache`, redundancy strategy headers) | resolve manifests and feeds, join, decode, cache recovered chunks | Chunk (`RetrieveChunk`, `cache`, `CacheChunk`) |
| `Swarm-Pin` on upload, `/pins`, `/pins/check` | track pinned roots, walk and verify them | Retention (by data on upload, by address for `POST /pins/{ref}`), Chunk (`SOURCE_LOCAL`) |
| `/tags` | keep tags in the API's storage; count split chunks; fold upload outcomes (`SEEN`, `SENT`, `STORED`, `SYNCED`) | Events (outcomes by `ref`) |
| `/soc`, `/feeds` POST | build single-owner chunks and feed manifests | Chunk, Postage |
| `POST /envelope/{a}` | issue a postage envelope | Postage (`StampChunk`) |
| `/stewardship` GET / PUT | walk content; check from the network; re-stamp with the request's batch and push again | Chunk (`SOURCE_NETWORK`, `UploadChunk`), Postage |
| `/pss/send` | build and mine a trojan chunk, stamp, upload | Postage, Chunk |
| `/pss/subscribe` | try-unwrap delivered chunks with the PSS key (the API's) | Events (`delivered_content`) |
| `/gsoc/subscribe` | match delivered single-owner chunks | Events (`delivered_addresses`) |
| `/grantee`, `Swarm-Act-*` headers | access-control trie and key derivation | Keys (`Agree`), Chunk, Postage |
| `/health`, `/readiness`, 503 while syncing | report core state | Status |
| `/peers`, `/topology`, `/stamps` (buy, top-up, dilute), `/stake`, `/wallet`, `/chequebook`, `/transactions`, `/reservestate`, `/redistributionstate`, `/loggers`, `/metrics`, pprof | serve operator routes | operator interface (section 9); until then, forwarded to the core |

## Appendix B (informative): the interface in Go, and the two packagings

One Go interface, satisfied by the core itself (one binary) or by an RPC client of it (separate processes). The envelope is written against the interface only, so it doesn't know which one it has. Names are illustrative.

```go
package core // the core node interface

type Chunks interface {
	RetrieveChunk(ctx context.Context, addr swarm.Address, o RetrieveOptions) (Retrieved, error) // verified
	HasChunk(ctx context.Context, addr swarm.Address) (bool, error)
	CacheChunk(ctx context.Context, ch swarm.Chunk) error                                   // validated, unstamped, evictable
	UploadChunk(ctx context.Context, ch swarm.Chunk, o UploadOptions) (Receipt, error)       // ch carries its stamp; o: mode, ref
}

type Postage interface {
	Batch(ctx context.Context, id []byte) (Batch, error)
	Batches(ctx context.Context, ownedOnly bool) ([]Batch, error)
	StampChunk(ctx context.Context, batchID []byte, ch swarm.Chunk) (*postage.Stamp, error) // postage.stamp; identity-keyed index reuse
}

type Retention interface {
	Retain(ctx context.Context, collection swarm.Address) (RetainSession, error) // Put(chunk) or PutAddress(addr), Done(), Cleanup()
	Release(ctx context.Context, collection swarm.Address) error
	Collections(ctx context.Context) ([]Collection, error)
}

type Events interface {
	Subscribe(ctx context.Context, f Filter) (<-chan Event, error)
}

type Keys interface {
	Agree(ctx context.Context, pub *ecdsa.PublicKey) ([]byte, error) // keys.agree; local only
}

type Status interface {
	Status(ctx context.Context) (NodeStatus, error)
}

// Node is what an API holds. A nil member means the capability is not offered.
type Node struct {
	Chunks    Chunks
	Postage   Postage
	Retention Retention
	Events    Events
	Keys      Keys
	Status    Status
}

var ( // classified errors, matched with errors.Is; map 1:1 to the RPC codes
	ErrNotFound    = errors.New("core: not found")
	ErrUnavailable = errors.New("core: unavailable")
	ErrInvalid     = errors.New("core: invalid")
	ErrBusy        = errors.New("core: busy")
)
```

**Separate processes** (default). The core binary serves the RPC. bee's HTTP API, or any other API, dials it and gets a `core.Node` backed by RPC:

```go
n, err := coreclient.Dial(ctx, "unix:///var/lib/bee/core.sock") // returns core.Node
if err != nil {
	return err
}
return beeapi.Serve(ctx, n, cfg) // bee's HTTP API: the envelope over n
```

**One binary** (packaging option), on acud's POC (`acud/bee@cli-embedding-poc`, `acud/envelope`):

```go
c, _ := cmd.NewCommand(
	cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, cfg *viper.Viper) error {
		return beeapi.Serve(ctx, b.Core(), cfg) // b.Core() returns core.Node, called natively
	}),
)
```

**Stability of the Go API.** `bee/v2` tags are application releases, not library semver, so the `core` package carries its own promise:
- additive changes within a bee minor release;
- removals only after one release of deprecation;
- the API's CI builds against bee `master` and the latest release.

Stamp issuance in the envelope is a decorator over `Chunks.UploadChunk`, in the manner of nectar's `StagedPut`. It holds an issuer for envelope-owned batches, or calls `Postage.StampChunk` for node-owned ones.

## References

- vertex — https://github.com/nxm-rs/vertex: `crates/swarm/rpc/proto/chunk.proto`, `crates/swarm/rpc/src/{grpc/chunk.rs,adapter.rs}`, `crates/swarm/stream`, `crates/ffi`, `docs/agents/api-surface.md`, `docs/architecture/node-types.md`
- nectar — https://github.com/nxm-rs/nectar: `crates/primitives/src/store`, `crates/postage-issuer`, `crates/postage-usage` (SBU1), `docs/RESTRUCTURE-PLAN.md`
- dipper — https://github.com/nxm-rs/dipper: `src/store.rs`
- envelope POC — https://github.com/acud/envelope, `acud/bee@cli-embedding-poc`
- bee — https://github.com/ethersphere/bee: `pkg/api/pb/chunkstream.proto`, `pkg/api/chunk_stream.go`, `pkg/postage/stamper.go`, `pkg/pushsync`, `pkg/pusher`, `pkg/storer`, `pkg/steward`, `pkg/accesscontrol`
- Bee Diet research — `ethersphere/bee@bee-diet-expetiments`: `bee_diet/research-summary.md`, `bee_diet/endpoint-graph` (`demo_graph/merged.json`), `contracts/` (gRPC seam prototype and benchmarks)
- SWIP PR #67 (SWIP-26, strictly typed chunks); SWIP PR #94 (`window.swarm` provider API)

## Copyright

Copyright and related rights waived via [CC0](https://creativecommons.org/publicdomain/zero/1.0/).
