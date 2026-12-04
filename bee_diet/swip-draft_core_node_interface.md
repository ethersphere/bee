---
SWIP: <to be assigned>
title: Core Node Interface
author: Calin Martinconi (@martinconic)
discussions-to: <URL>
status: Draft
type: Standards Track
category: Interface
created: 2026-12-03
---

<!-- Bee Diet task 0.
Rev 9 (2026-12-04): rev 7 kept as the base. Fixes and additions from review 05: StampChunk takes the chunk and
reuses the index per identity (as bee does); chunk_type inferred when unset, checked when set (SWIP-26); retention by
data or by address; SEEN upload outcome; delivered-content restricted over RPC; envelope hardening; operator-side
metrics/pprof/loggers/tracing; migration step 2 split into 2a/2b with a benchmark gate; chunk-stream deprecation;
Go API stability; honest release wording; nectar-envelope name collision. Rev 9.1: non-Go envelopes via the
Go envelope's RPC; separate envelope repository at step 0; open question on a Chunk + Status first version.
Rev 7 (2026-12-04): the envelope does the RPC as well as the files. The core is a library with an in-process
interface only and no listener but p2p. The envelope embeds it and serves every external surface: the HTTP API (user
and operator), the RPC (gRPC, wire-compatible with vertex chunk.proto) and the browser WebSocket stream.
Rev 6: two parts, the whole API in the envelope. Rev 4.1: endpoint-graph check (CacheChunk, SOURCE_LOCAL, envelope state).
Rev 4: primitives, not features. Full history in history/.
Not submitted. Open questions are marked (?) and collected at the end. -->

# Core Node Interface

## Simple Summary

Split a Swarm node into two parts:
- a **core** that takes part in the network: storage, routing, sync, postage, incentives;
- an **envelope** that serves everything users build on top: files, websites, feeds, access control, messaging, pinning.

The envelope also does all the talking to the outside: the HTTP API, for users and for operators, and the RPC, for programs and other languages. The core has no listener except the Swarm network itself.

The core offers the envelope a small set of **primitives**, as an in-process interface: chunks in and out, retention, postage, events, keys and status. It knows nothing about files, manifests, HTTP or RPC. The envelope embeds the core, builds every feature on those primitives, and presents them over HTTP and RPC. Its code, API versions and review cycle are its own; operators still install one binary that contains both.

This SWIP fixes the line between the two, the primitives that cross it, and the RPC through which the envelope offers them to outside programs.

## Motivation

**One codebase, two products.** A bee node is a network participant and an application server in one codebase, behind one HTTP API, released as one unit. Files, directories, manifests, feeds, erasure coding, encryption, access control, tags, pinning and messaging are conventions on top of chunks, not protocol. HTTP and RPC are ways of presenting them. Keeping all of it in the node costs three things:

1. **Availability.** A defect in application or API code is a defect in the node. Bugs in application code have taken down full nodes through an always-exposed API, without touching the protocol.
2. **Coupling.** Every new file format, feed scheme or API change needs a node release, and adds review and maintenance surface to the code that most needs to stay small. Node changes ship together with API changes nobody asked for, and the other way round.
3. **No layer to build on.** Programs and other implementations have nothing narrower than the full HTTP API to target. vertex (Rust) and bee (Go) have each grown their own chunk-level interface, and the two only nearly agree.

**This layering already exists.** The nexum stack is built this way:
- **vertex** keeps its node behind typed Rust traits. Its gRPC service is a separate crate (`vertex-swarm-rpc`) built on those traits, and none of its surfaces serves files or manifests.
- **nectar** holds the feature code (file, manifest, feeds, stamp issuance), written against a chunk store interface only.
- **dipper** is a program that runs nectar's file and manifest code over vertex's gRPC.

The same split, specified once, lets bee shed its application layer and its APIs without breaking their users. And because the RPC is shared, programs written for one implementation run against another.

## Specification

The key words MUST, MUST NOT, REQUIRED, SHOULD, SHOULD NOT, RECOMMENDED and MAY are to be interpreted as described in RFC 2119.

### 1. Roles

```
  users, bee-js     ──HTTP API (bee API, unchanged)──┐
  operators         ──HTTP API (operator routes)─────┤
  programs, dipper  ──RPC (gRPC, swarm.chunk.v1 …)───┤
  browsers          ──WebSocket (swarm-chunk-v1)─────┤
                                                     ▼
       ENVELOPE  files · manifests · feeds · access control · tags · pinning
                 pss/gsoc · stamping · HTTP API · RPC · WebSocket
                                                     │
                     core node interface (this SWIP), in process:
                       Chunk · Status · Postage · Retention · Events · Keys
                     operator interface (companion SWIP), in process
                                                     ▼
       CORE      keys · p2p · retrieval · push/pull-sync · store
                 postage state · accounting · incentives
                 (no listener but the Swarm network)
```

**Core.** The Swarm node proper. It owns:
- the node's keys;
- p2p, topology and discovery;
- retrieval, push-sync and pull-sync;
- the local store (cache, reserve, upload queue, retained collections);
- postage state from the chain;
- accounting and settlement;
- storage incentives.

It offers the **core node interface** (this SWIP) and the **operator interface** (section 9) to the envelope that embeds it, in process. It MUST NOT open any listener other than the Swarm network's. It MUST NOT need to interpret any chunk payload above the chunk layer.

**Envelope.** Everything users and programs touch. It:
- embeds the core and starts it;
- splits and joins files, erasure-codes, encrypts;
- builds manifests and websites, feeds, access control;
- keeps tags and upload bookkeeping, pin bookkeeping;
- handles messaging (PSS, GSOC) on the client side, and stamp issuance;
- serves **every external surface**:
  - the HTTP API, user and operator routes alike (for bee: `openapi/Swarm.yaml`, at its current addresses);
  - the RPC (section 8);
  - the WebSocket chunk stream.

It reaches the core **only** through the core node interface and the operator interface. It keeps its own durable state (tags, pin metadata, issuer counters for batches it owns, its own keys) in its own storage, never in the core's stores. The only state it leaves in the core is what it explicitly retains (section 5.4).

**Shared types.** Chunk types, BMT, stamp and batch types, crypto, and the interface definitions are used by both parts and carry no state.

### 2. The contract

The core serves **primitives, never features**:
- A chunk it returns **is the chunk at that address**.
- A chunk it accepts **is valid and validly stamped**.
- **Nothing it holds is shaped by an envelope's data structures.**

The envelope may be replaced or upgraded without touching the core's state, except for what it explicitly asked the core to retain.

### 3. Deployment and surfaces

**The core always runs embedded in an envelope**, as a library in the same process. The envelope receives the core's interfaces as native objects, so the boundary costs no serialization.

Everything outside that process reaches the node through the envelope:

| who | surface | served by |
|---|---|---|
| users, bee-js, dapps | HTTP API (user routes) | envelope |
| operators, their tooling | HTTP API (operator routes) | envelope, mapped onto the operator interface |
| programs and libraries in any language (dipper-like) | RPC: gRPC, section 8 | envelope, a thin projection of the core node interface |
| browsers working with chunks | WebSocket, subprotocol `swarm-chunk-v1` | envelope |

The RPC and the WebSocket stream are projections of the core node interface: for each RPC operation the envelope calls the matching core operation, with the same validation, capability and error semantics. The envelope MAY add its own RPC services for its features (files, manifests, feeds); those are not standardized here.

An envelope written in another language (for example JavaScript) uses the core the same way: through the Go envelope's RPC, which projects the core node interface one-to-one. The core itself still runs only embedded in the Go envelope.

### 4. Services and capabilities

| service | purpose | bootnode | light | full |
|---|---|---|---|---|
| **Chunk** | retrieve, has, cache, upload chunks | — | REQUIRED | REQUIRED |
| **Status** | mode, readiness, capabilities | REQUIRED | REQUIRED | REQUIRED |
| **Postage** | batch facts; stamping with node-owned batches | — | REQUIRED (read); MAY (stamp) | REQUIRED (read); MAY (stamp) |
| **Retention** | keep chunk collections from eviction | — | MAY | REQUIRED |
| **Events** | upload outcomes; chunks delivered to this node | — | REQUIRED (outcomes) | REQUIRED |
| **Keys** | key agreement with the node key | — | MAY | MAY |

A core MUST NOT offer a service its mode can't back. `Status` lists exactly what is offered. A client that needs something missing MUST NOT fall back silently.

"Client" below means whatever calls an operation: the envelope's own code in process, or an outside program through the envelope's RPC.

### 5. Primitives

Common rules for all operations are in section 6. Terms:
- **address:** 32 bytes.
- **chunk data:**
  - CAC: `span(8, LE) ‖ payload(1..4096)`; address = BMT hash.
  - SOC: `id(32) ‖ signature(65) ‖ span(8) ‖ payload(1..4096)`; address = `keccak256(id ‖ owner)`.
- **stamp:** 113 bytes, `batch_id(32) ‖ index(8) ‖ timestamp(8) ‖ signature(65)`.
- **identity** of a chunk: for a CAC, its address; for a SOC, `keccak256(address ‖ wrapped chunk address)`. Two payloads under one SOC address have different identities.

#### 5.1 Chunk

**`RetrieveChunk(address, cache, source) → chunk`**
- **Source:**
  - `ANY` looks locally, then on the network.
  - `LOCAL` never leaves the node (reading back content just uploaded, integrity checks).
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
- `ready` is the core's own readiness, which the envelope reflects in its health endpoints. `capabilities` names the services and options offered (e.g. `chunk`, `retention`, `postage.stamp`, `keys.agree`).

#### 5.3 Postage

**`GetBatch(batch_id)` and `ListBatches(owned_only) → { id, owner, depth, bucket_depth, immutable, usable, value }`**
- Chain-derived batch facts, so an envelope can issue stamps itself and check usability.

**`StampChunk(batch_id, address, data) → stamp`** (capability `postage.stamp`)
- For batches **owned by the node key** only.
- The core computes the chunk's identity from `address` and `data`.
- For an identity already stamped on this batch it MUST reuse that index with a newer timestamp, as bee's stamper does today. Otherwise it assigns a new index in the address's bucket from its issuer state.
- Two different identities MUST NOT receive the same index on the same batch.
- Upload stays a single path: stamp first, then `UploadChunk`.

#### 5.4 Retention

**`Retain(collection, items…)`** (stream)
- The core keeps the given chunks out of eviction until the collection is released.
- `collection` is a 32-byte identifier chosen by the client; for bee it is the pinned root reference.
- Each item is either:
  - **a chunk** (address and data), which the core validates and stores (used on upload, so nothing races eviction); or
  - **an address alone.** The core retains it if held locally, retrieves it otherwise (used to pin existing content without moving it through the envelope).
- Each item is answered (`NOT_FOUND` / `UNAVAILABLE` if an address can't be obtained). No stamp is needed: retention is local.

**`Release(collection)`, `ListCollections() → collection ids`, `HasCollection(collection)`**

Retention is the only state an envelope can leave in the core. It MUST survive restarts, and it MUST NOT count towards the reserve.

#### 5.5 Events

**`Subscribe(filter) → stream of events`**
- **`upload` events:** `{ address, ref, outcome: SEEN | SENT | STORED | SYNCED | FAILED, receipt }` for `DEFERRED` uploads. `SEEN` means the chunk was already in the upload queue under the same batch (bee's tag `Seen` count). The core MUST keep undelivered outcomes across restarts until a subscriber has received them, up to a bound it advertises in `Status`. (?)
- **`delivered` events:** `{ address, data, stamp }` for valid chunks the node accepts through push-sync, filtered either by an address set (single-owner chunk subscriptions) or by content-addressed chunks only (message delivery). Delivery is best effort while subscribed. The content-only filter (capability `events.content`) exposes everything the node receives, so over RPC it is offered only on a local or authenticated channel.

Slow subscribers are disconnected, not buffered without bound.

#### 5.6 Keys

**`Agree(public_key) → shared_secret`** (capability `keys.agree`)
- ECDH between the node key and a secp256k1 public key; returns the x coordinate.
- Exists so that content already encrypted to the node key (bee access control) stays readable.
- Offered to the envelope in process only, never over RPC.

Keys that exist only for envelope features (bee's PSS key) belong to the envelope, not the core.

### 6. Common rules

These hold for the in-process interface and for every RPC projection of it.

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
| `INVALID` | malformed input, address mismatch, invalid stamp, unknown or unusable batch, missing capability | MUST NOT retry unchanged |
| `BUSY` | over a bound | retry with back-off |
| `INTERNAL` | anything else | MAY retry |

`message` is for humans: never parsed, never carrying internal state. `UNSPECIFIED` is treated as `INTERNAL`.

**Resource bounds** (policy; values RECOMMENDED):

| bound | answer | recommended |
|---|---|---|
| one request frame (RPC) | `INVALID` / call rejected | 8 KiB per chunk item |
| uploads in flight per stream | stop reading | 32 |
| retrievals in flight per stream | stop reading | scale with connected peers, cap 1024 |
| queued requests per stream (WebSocket) | `BUSY` | 1024 |
| event backlog per subscriber | disconnect | implementation-defined, advertised |
| reply write to a slow reader | reset | minutes |

### 7. Security

- **The core is not reachable from outside.** It opens no listener but the Swarm network's, so its primitives are reachable only through what the envelope chooses to serve.
- **The envelope decides exposure, within limits:**
  - The RPC listens on loopback or a Unix domain socket with owner-only permissions by default.
  - Any other address requires an authenticated channel (mutual TLS or equivalent).
  - `postage.stamp`, `retention` and `events.content` are offered over RPC only on an authenticated or local channel. `keys.agree` is never offered over RPC.
  - The operator routes MUST NOT become reachable more widely than they are today.
- **Untrusted input.** The core validates every call (section 5) and bounds its work (section 6), whoever the caller is. It does not trust its own envelope: faulty envelope code must not be able to put invalid or unpaid chunks into the reserve.
- **Hardening the envelope.** The envelope parses untrusted input (manifests, tries, joiner trees, headers) in the core's process, so:
  - every goroutine it starts runs under panic recovery, not only its HTTP handlers;
  - per-request work is bounded: walk depth and fan-out, bytes read, time;
  - process memory is limited (`GOMEMLIMIT`).

  Embedding removes the core's user-facing attack surface; it does not isolate the core from an envelope that exhausts memory. These measures are the protection against that.

- **No raw state.** Neither the interface nor the RPC exposes the core's key/value stores, keys, or database access. Anything new gets a primitive, in a SWIP.
- **Exposure.** `HasChunk`, `served_by` and delivered events reveal local holdings and peers. The envelope offers them only where its APIs already did.

### 8. RPC (served by the envelope)

The RPC lets programs outside the envelope's process (CLIs, services, other languages) use the core's primitives through the envelope. Every RPC operation maps one-to-one onto a core node interface operation.

#### 8.1 Chunk service, `swarm.chunk.v1`

Messages and field numbers are those of vertex `chunk.proto` (`vertex.swarm.chunk.v1`); additions are marked. vertex conforms by renaming its package, and dipper can drive any conforming envelope.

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
}
message UploadReceipt { bytes address = 1; bytes storer = 2; bytes signature = 3; bytes nonce = 4; uint32 storage_radius = 5; }
message UploadChunkResponse { oneof result { UploadReceipt receipt = 1; ChunkError error = 2; } }

// WebSocket surface: one stream multiplexing the operations.
message Request  { oneof body { RetrieveChunkRequest retrieve = 1; UploadChunkRequest upload = 2; HasChunkRequest has = 3; } }
message Response { oneof body { RetrieveChunkResponse retrieve = 1; UploadChunkResponse upload = 2; HasChunkResponse has = 3; } }
```

#### 8.2 Other services, `swarm.core.v1`

`Keys` is deliberately absent: key agreement never leaves the process.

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
  rpc Release(ReleaseRequest) returns (ReleaseResponse);
  rpc ListCollections(ListCollectionsRequest) returns (stream CollectionInfo);
  rpc HasCollection(HasCollectionRequest) returns (HasCollectionResponse);
}
message RetainRequest  { bytes collection = 1; bytes address = 2; bytes data = 3; } // data empty: retain by address
message RetainResponse { bytes collection = 1; bytes address = 2; swarm.chunk.v1.ChunkError error = 3; }
message ReleaseRequest { bytes collection = 1; }
message ReleaseResponse { swarm.chunk.v1.ChunkError error = 1; }
message ListCollectionsRequest {}
message CollectionInfo { bytes collection = 1; uint64 chunks = 2; }
message HasCollectionRequest  { bytes collection = 1; }
message HasCollectionResponse { bool exists = 1; }

service Events { rpc Subscribe(SubscribeRequest) returns (stream Event); }
message SubscribeRequest {
  bool upload_outcomes = 1;
  repeated bytes delivered_addresses = 2;   // single-owner chunk subscriptions
  bool delivered_content = 3;               // every content-addressed chunk delivered (message delivery); events.content
}
enum Outcome { OUTCOME_UNSPECIFIED = 0; OUTCOME_SENT = 1; OUTCOME_STORED = 2; OUTCOME_SYNCED = 3; OUTCOME_FAILED = 4; OUTCOME_SEEN = 5; }
message UploadOutcome { bytes address = 1; uint64 ref = 2; Outcome outcome = 3; swarm.chunk.v1.UploadReceipt receipt = 4; }
message Delivered     { bytes address = 1; bytes data = 2; bytes stamp = 3; }
message Event { oneof kind { UploadOutcome upload = 1; Delivered delivered = 2; } }
```

#### 8.3 Transport rules

- **gRPC:** the services above. Only those the core's mode supports are registered, all visible through server reflection and the standard health service. Item outcomes travel in messages; gRPC status codes are for transport and stream failures only. Trace context MAY travel as W3C `traceparent` metadata.
- **WebSocket:** `Chunk` only, subprotocol `swarm-chunk-v1`, one `Request`/`Response` per binary message, ping/pong keepalive. A client that offered the subprotocol and didn't get it selected MUST NOT send requests. This is the surface browsers use.

**Versioning.** Changes within `v1` are additive only, field numbers are never reused, and unknown fields are ignored. A change of meaning is `v2`. Implementations SHOULD run a protobuf breaking-change check in CI against the published schemas. Clients learn the version and capabilities through `Status`.

### 9. Operator interface

Functions that act with the node's identity or money belong to the core:
- peers and topology, accounting and settlement;
- wallet and chequebook, staking;
- batch purchase, top-up and dilution;
- reserve and redistribution state, logging and profiling.

The envelope also needs the core's cross-cutting operator state to keep today's routes working:
- the core's Prometheus registry, merged into the envelope's `/metrics`;
- profiling (`/debug/pprof`), which is process-wide when embedded;
- the core's logger registry, for `/loggers`;
- trace context carried across the interface (in process through `context`, over RPC as `traceparent`).

The core offers them to the envelope through a typed **operator interface**, in process, specified in a companion SWIP. The envelope serves their HTTP routes (for bee, today's operator API at today's addresses), and MAY also offer them over RPC on a local or authenticated channel.

**End state: the core serves no HTTP and no RPC.** Until the operator interface exists, the core MAY keep its operator routes as an HTTP handler, which the envelope mounts unchanged into its own server.

### 10. Inside the envelope (informative)

How an envelope is organized is its own business. The nexum layout is RECOMMENDED, because it keeps the presentation thin and the feature code reusable:
- **Feature code as libraries.** File, manifest, feed, access-control, tags, pinning, messaging and stamp-issuance code takes only the core interfaces it needs, and contains no HTTP or RPC. The same code can then be driven by the HTTP API, the RPC, or a CLI.
- **Presentation as thin layers.** HTTP handlers, RPC services and the WebSocket stream decode requests, call the libraries or the core, and encode responses.
- **Tiered modules.** Each module depends only on its own tier and below, as in nectar.

Shared types (chunks, BMT, stamps, crypto, the interface definitions) live in a module both parts import.

### 11. Migration (bee)

Each step keeps the HTTP API byte-compatible. Each step is accepted only when the OpenAPI conformance checks and the beekeeper suite pass against the envelope binary.

| step | change | core | envelope serves |
|---|---|---|---|
| 0 | embedding hooks (`cmd.NewCommand`, `WithPostNodeStart`); `Bee` exposes the interface; the envelope lives in its own repository (acud's POC: module `github.com/ethersphere/envelope`) | serves everything, as today | mounts the core's router: pure pass-through |
| 1 | `Chunk`, `Status`; RPC `swarm.chunk.v1` | the rest | `/chunks`, `/chunks/stream`, `/soc` GET, health, readiness; gRPC Chunk |
| 2a | `CacheChunk`, `SOURCE_LOCAL` / `SOURCE_NETWORK` | the rest | download paths: `GET /bytes`, `/bzz`, `/feeds`, `/soc`, `GET /stewardship` |
| 2b | `Postage`, `Retention`, `Events` (upload outcomes) | the rest | upload paths: `POST /chunks`, `/bytes`, `/bzz`, `/soc`, `/feeds`, `/tags`, `/pins`, `/envelope`, `PUT /stewardship`; gRPC core services |
| 3 | `Events` (delivered), `Keys` | operator routes | `/pss`, `/gsoc`, `/grantee` and ACT headers |
| 4 | the core stops serving user routes | operator routes as a mounted handler | all user routes; mounts operator routes |
| 5 | operator interface (companion SWIP) | **no HTTP, no RPC** | every route, user and operator; all RPC |

**Why 2a before 2b.** Downloads carry no state and are the bulk of traffic, so they prove the boundary under load before anything that writes.

**Benchmark gate.** Before 2b, measure end-to-end upload and download of a 100 MB file against a real network: the envelope binary vs today's monolith (embedded must be within noise), and the gRPC binding over a Unix socket for outside programs.

**Chunk stream.**
- Step 1 adds `swarm-chunk-v1` beside `bee-chunk-stream-v1` on `/chunks/stream`.
- `bee-chunk-stream-v1` is deprecated in the release after step 2b and removed two releases later.
- bee-js negotiates the new subprotocol first.

**Keeping the line.** The boundary should be enforced by structure, not review. From step 1, CI SHOULD run `endpoint-graph` (or an import-rule linter) as a check that fails if any envelope code reaches a core package other than through the interface. At step 5 the rule becomes absolute: the envelope imports no core package except the interface, and the core imports no HTTP or RPC package.

## Rationale

**Two parts; presentation lives with the envelope.** The core changes when the protocol does. The envelope changes when data conventions or users' needs do. HTTP and RPC are presentation, and presentation changes with the envelope:
- **It's how the features are offered,** so it changes when they do.
- **The core stays minimal.** No listener but p2p, no HTTP or gRPC dependency, no serialization on its boundary. An empty attack surface towards users is the strongest isolation an in-process split can give.
- **Releases decouple.** An API version (`Swarm.yaml`, bee-js), an RPC addition or a new surface ships with the envelope, without a core release.

This is what the Bee Diet kick-off described: the core offers an RPC-*shaped* service, handed to the envelope as an object, and the RPC *front end* lives outside the core. In nexum likewise, vertex's gRPC is a separate crate over the node's traits, not part of the node.

**Embedded, not a separate process.** The core always runs inside its envelope:
- The boundary then costs nothing. Bee Diet measurements (in-memory gRPC, 4 KB chunks, push stubbed) put a gRPC hop at about 15 µs per chunk against 7 µs direct; in process there is no hop at all.
- Fault isolation between users and the node comes from the core having no listener of its own, not from a process boundary.
- Programs that want a process boundary get one from the envelope's RPC, with the same semantics as the in-process interface.

What embedding does not give is fault isolation between envelope and core: they share a heap. A process split was considered and left out of scope. The hardening in section 7 (panic recovery everywhere, per-request bounds, a memory limit) is the protection, and the core's lack of any user-facing listener removes the rest of its attack surface.

**Primitives, not features.** The core offers what only a node can do: talk to the network, keep data, read the chain, sign with its key. Every feature is a composition of those. Appendix A shows the six services cover bee's entire user API.

The alternative is a service per feature (upload sessions, tags, pins, PSS, GSOC, stewardship, access control). It freezes one implementation's internals into a public contract, multiplies the state an envelope can leave in the core, and still leaves feature code in the core. vertex offers chunk, node and reserve services and nothing feature-shaped.

**The primitive set was checked against bee's actual dependencies.** The Bee Diet research (`bee_diet/research-summary.md`) contributes three things:
- **a package classification** into essential, shared and envelope, which section 1 follows;
- **a method:** cut by the method each handler actually calls, not by package, because `pkg/api` imports nearly everything;
- **a tool**, `endpoint-graph`, that traces every route's calls.

Its merged graph of bee's 37 user routes shows about fifty distinct core call sites. All of them collapse onto the six services. It also exposed three needs that an API-level reading misses:
- read paths *write* recovered chunks back into the cache (15 routes) → `CacheChunk`;
- uploads read back what they just wrote, locally only → `SOURCE_LOCAL`;
- tags live in the storer's own index store → envelope-owned state.

**RPC: vertex's shape, kept.** vertex `chunk.proto` is the only chunk RPC with an independent client in use. Keeping its messages and field numbers makes vertex conformant by a rename and lets dipper drive a bee envelope. Additions are limited to what bee's API needs:
- error codes, so a client can tell retryable from final;
- cache and source hints (`Swarm-Cache`, stewardship, local read-back);
- `CacheChunk`, for chunks the envelope reconstructs;
- deferred mode (`Swarm-Deferred-Upload`);
- a per-item error on `HasChunk`.

**Stamping is the envelope's job, with one exception.** Issuing a stamp is a client concern (nectar's issuer is for clients; the node only verifies). Issuer counters can even live in the batch itself (nectar SBU1), so an envelope with its own key needs nothing from the core except batch facts.

Bee's existing batches, though, are owned by the node key. So `StampChunk` lets the core stamp for them, and uploads stay a single path: stamp first, then upload. It reuses the index for an identity already stamped on the batch, as bee's stamper does, so re-uploads and feed updates don't spend new slots. Identity, not address, separates different payloads under one SOC address.

**Chunk types.** Today the address alone tells CAC from SOC, so an unset type is inferred. A declared type is checked, so a client's intent can't be silently reinterpreted. Further types are left to SWIP-26 (by vertex's author) rather than closed off here.

**Validation is not optional.** Trust belongs to the side that can check, declared once, not chosen per request. vertex's per-request `validate` flag (documented as "trusted by default", enforced by default) is the ambiguity this removes. Bee already fully verifies every pre-signed stamp on `/chunks/stream`, so the cost is known and small.

**Retention carries data.** Retaining by address alone would race eviction, because the chunk might be gone before the call lands. Passing the chunk makes `Retain` self-contained. The core deduplicates by address.

**Deferred outcomes are durable.** Tags report whether uploaded content reached the network. Losing outcomes across a restart would make that report wrong.

**Keys stay in the core.** Only node-key operations that existing data depends on cross the line (`StampChunk`, `Agree`). `Agree` never leaves the process. Keys only the envelope needs (PSS) move to the envelope.

**NOT_FOUND vs UNAVAILABLE.** Swarm cannot prove absence, so both are retryable. They differ in what the core learned. Today bee and vertex use them the other way round:

| situation | bee `/chunks/stream` | vertex | this SWIP |
|---|---|---|---|
| responsible peers asked, none had it | `NOT_FOUND` | `UNAVAILABLE` (retrieval exhausted) | `NOT_FOUND` |
| no usable peer to ask | `UNAVAILABLE` | `NOT_FOUND` (no storer) | `UNAVAILABLE` |
| reachable peers failed (timeout, accounting) | `ERROR` / `UNAVAILABLE` | `UNAVAILABLE` | `UNAVAILABLE` |

**Naming.** "Envelope" is the Bee Diet name for the part that serves users and programs. It is unrelated to bee's existing `/envelope/{address}` endpoint (postage envelopes), which becomes an envelope route like any other, and to nectar's `nectar-envelope` crate (sealed messages).

## Backwards compatibility

- **Network protocols, chunk and stamp formats, keys, data directory:** unchanged.
- **HTTP API, user and operator routes:** unchanged, at the same addresses, at every migration step (section 11).
- **`/chunks/stream`:** keeps `bee-chunk-stream-v1` for a deprecation window (section 11); `swarm-chunk-v1` is negotiated beside it.
- **vertex and dipper:**
  - a package rename (`vertex.swarm.chunk.v1` → `swarm.chunk.v1`);
  - `validate` stops mattering;
  - `chunk_type = CONTENT` keeps meaning "content or inferred";
  - the NOT_FOUND / UNAVAILABLE mapping changes as tabled in the rationale, pending vertex's agreement.
- **Single binary:** at every step bee ships as one binary, the envelope with the core inside.
- **Tags:** bee keeps tags inside its storer today. At step 2, existing tags move into the envelope's own storage once, at first start, so tag IDs and counters stay valid. (?)

## Conformance (definition of done)

**Core** (exercised in process, and through any RPC projection):

1. **Valid uploads.** A CAC (1-byte and 4096-byte payload) and a SOC, validly stamped, upload `DIRECT` with a receipt carrying their address, and `DEFERRED` with an outcome on `Events` carrying the `ref`.
2. **Bad uploads.** An address mismatch, or a stamp with a wrong length, a bad signature, or an index outside its bucket, is `INVALID` and nothing is pushed. A synced core answers an unknown batch `INVALID`, an unsynced core `UNAVAILABLE`.
3. **Retrieve, has and cache.** Retrieve returns only verified data. `SOURCE_NETWORK` never answers from the local store, and `SOURCE_LOCAL` never touches the network. `HasChunk` never touches the network. `CacheChunk` rejects data that doesn't match its address, and a cached chunk is then served by `SOURCE_LOCAL`.
4. **Postage.** `StampChunk` produces a stamp that `UploadChunk` accepts. Stamping the same identity twice yields the same index with a newer timestamp; two identities never share an index. A batch the node key doesn't own is `INVALID`.
5. **Retention.** Retained chunks survive cache pressure and restart until released, and don't count towards the reserve. Retain by address works for held and for missing chunks.
6. **Events.** Deferred outcomes undelivered at shutdown are delivered after restart. A slow subscriber is disconnected, and memory stays bounded.
7. **Capabilities.** A bootnode offers `Status` only. A light node answers `HasChunk` without error. `Status` lists exactly what is offered.
8. **No listeners.** The core opens no listener other than the Swarm network's.

**Envelope RPC and WebSocket:**

9. **Streams and bounds.** One reply per request, out of order, each with its address. The stream survives invalid items. Memory plateaus under a flood.
10. **Fields.** `validate=false` changes nothing. A declared `SINGLE_OWNER` on content data is `INVALID`.
11. **Exposure.** By default the RPC listens only locally. `postage.stamp`, `retention` and `events.content` are refused on an unauthenticated remote channel. No `Keys` service exists.
12. **Interop.** dipper's chunk and mantaray commands succeed against a bee envelope. The `Chunk` conformance suite passes against vertex.

**Bee migration:**

13. At every step of section 11, the OpenAPI conformance checks and the beekeeper suite pass against the envelope binary.

## Out of scope (deliberately)

- **The operator interface** (section 9): a companion SWIP.
- **New user features**, and changes to the HTTP API.
- **Envelope-specific RPC** (files, manifests, feeds over RPC): an envelope may offer it; it is not standardized here.
- **Running the core in a separate process from its envelope.**
- **Node and reserve introspection beyond `Status`:** vertex's `Node` and `Reserve` services are candidates for the operator SWIP.
- **How an envelope is organized inside** (section 10 is a recommendation only).
- **The authentication mechanism itself.**

Each extends this interface without changing it.

## Open questions

1. **Event durability:** is "keep undelivered upload outcomes until received, up to an advertised bound" right, or should the envelope own durability by polling per `ref`?
2. **Delivered events for message delivery:** stream every content-addressed chunk to the envelope (simple), or let the envelope register a filter the core runs (cheaper, but puts envelope logic in the core)?
3. **Node stamping:** permanent, or until existing node-owned batches expire? This decides whether the core keeps issuer state at all.
4. **`Agree`:** keep the node key for ACT forever, or migrate ACT to an envelope key with a re-encryption path?
5. **Status codes:** do bee and vertex accept the NOT_FOUND / UNAVAILABLE mapping?
6. **Remote RPC floor:** mutual TLS, or any authenticated channel?
7. **Benchmarks:** RPC figures for outside programs (UDS and TCP, real push and retrieval) before step 2.
8. **Tag migration:** move existing storer tags into the envelope once, or let them drain and start fresh?
9. **Envelope RPC for features:** should a later SWIP standardize file and manifest RPC (so dipper-like tools needn't reimplement them), or should that stay in libraries?
10. **Typed chunks:** confirm the `chunk_type` rule with SWIP-26's author (also vertex's author), together with the package rename and status codes.
11. **First version's scope:** should the first merged version of this SWIP contain only `Chunk` and `Status` (what migration step 1 needs), with `Postage`, `Retention`, `Events` and `Keys` added in later revisions as the migration reaches them?

## Appendix A (informative): bee's API on the core primitives

| bee route / header | envelope does | core primitives |
|---|---|---|
| `GET /chunks/{a}`, `/chunks/stream` | serve chunks | Chunk |
| `HEAD /chunks/{a}` | local presence | Chunk (`HasChunk`) |
| `POST /chunks`, `/chunks/stream` put | stamp (if batch id), upload | Postage (`StampChunk`), Chunk (`UploadChunk`) |
| `POST /bytes`, `POST /bzz` (`Swarm-Deferred-Upload`, `Swarm-Encrypt`, `Swarm-Redundancy-Level`) | split, encrypt, erasure-code, build manifests (reading back what was just written), stamp, upload, count tags | Postage, Chunk (`DIRECT` / `DEFERRED`, `SOURCE_LOCAL`), Events (outcomes) |
| `GET /bytes`, `GET /bzz`, `GET /feeds`, `GET /soc` (`Swarm-Cache`, redundancy strategy headers) | resolve manifests and feeds, join, decode, cache recovered chunks | Chunk (`RetrieveChunk`, `cache`, `CacheChunk`) |
| `Swarm-Pin` on upload, `/pins`, `/pins/check` | track pinned roots, walk and verify them | Retention (by data on upload, by address for `POST /pins/{ref}`), Chunk (`SOURCE_LOCAL`) |
| `/tags` | keep tags in envelope storage; count split chunks; fold upload outcomes (`SEEN`, `SENT`, `STORED`, `SYNCED`) | Events (outcomes by `ref`) |
| `/soc`, `/feeds` POST | build single-owner chunks and feed manifests | Chunk, Postage |
| `POST /envelope/{a}` | issue a postage envelope | Postage (`StampChunk`) |
| `/stewardship` GET / PUT | walk content; check from the network; re-stamp with the request's batch and push again | Chunk (`SOURCE_NETWORK`, `UploadChunk`), Postage |
| `/pss/send` | build and mine a trojan chunk, stamp, upload | Postage, Chunk |
| `/pss/subscribe` | try-unwrap delivered chunks with the PSS key (envelope-owned) | Events (`delivered_content`) |
| `/gsoc/subscribe` | match delivered single-owner chunks | Events (`delivered_addresses`) |
| `/grantee`, `Swarm-Act-*` headers | access-control trie and key derivation | Keys (`Agree`), Chunk, Postage |
| `/health`, `/readiness`, 503 while syncing | report core state | Status |
| `/peers`, `/topology`, `/stamps` (buy, top-up, dilute), `/stake`, `/wallet`, `/chequebook`, `/transactions`, `/reservestate`, `/redistributionstate`, `/loggers`, `/metrics`, pprof | serve the operator routes | operator interface (section 9); until then, the core's mounted handler |
| gRPC `swarm.chunk.v1`, `swarm.core.v1` (new) | project calls one-to-one | the matching service |

## Appendix B (informative): bee in-process API and embedding

Shaped after nectar's store traits: envelope code takes only the interfaces it needs. The envelope's RPC services are thin adapters over the same interfaces. Names are illustrative.

```go
package core // the core node interface, in process

type Chunks interface {
	RetrieveChunk(ctx context.Context, addr swarm.Address, o RetrieveOptions) (Retrieved, error) // verified
	HasChunk(ctx context.Context, addr swarm.Address) (bool, error)
	CacheChunk(ctx context.Context, ch swarm.Chunk) error // validated, unstamped, evictable
	UploadChunk(ctx context.Context, ch swarm.Chunk, o UploadOptions) (Receipt, error) // ch carries its stamp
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
	Agree(ctx context.Context, pub *ecdsa.PublicKey) ([]byte, error) // keys.agree; never projected to RPC
}

type Status interface {
	Status(ctx context.Context) (NodeStatus, error)
}

// Node is what the core hands to the envelope that embeds it. A nil member
// means the capability is not offered in this mode.
type Node struct {
	Chunks    Chunks
	Postage   Postage
	Retention Retention
	Events    Events
	Keys      Keys
	Status    Status
	Operator  http.Handler // until step 5: the core's operator routes, mounted by the envelope
}

var ( // classified errors, matched with errors.Is
	ErrNotFound    = errors.New("core: not found")
	ErrUnavailable = errors.New("core: unavailable")
	ErrInvalid     = errors.New("core: invalid")
	ErrBusy        = errors.New("core: busy")
)
```

Embedding, on acud's POC (`acud/bee@cli-embedding-poc`, `acud/envelope`). The envelope starts its HTTP API and its RPC from the same handle:

```go
c, _ := cmd.NewCommand(
	cmd.WithExtraCommands(envcmd.All()...),
	cmd.WithCommandFlags("start", envapi.Flags),
	cmd.WithPostNodeStart(func(ctx context.Context, b *node.Bee, cfg *viper.Viper) error {
		n := b.Core() // core.Node
		if err := envapi.Start(ctx, n, cfg); err != nil { // HTTP API, user and operator routes
			return err
		}
		return envrpc.Start(ctx, n, cfg) // gRPC swarm.chunk.v1 / swarm.core.v1, WebSocket swarm-chunk-v1
	}),
)
```

**Stability of the Go API.** `bee/v2` tags are application releases, not library semver, so the `core` package carries its own promise:
- additive changes within a bee minor release;
- removals only after one release of deprecation;
- the envelope's CI builds against bee `master` and the latest release.

Stamp issuance in the envelope is a decorator over `Chunks.UploadChunk`, in the manner of nectar's `StagedPut`. It holds an issuer for envelope-owned batches, or calls `Postage.StampChunk` for node-owned ones.

## References

- vertex — https://github.com/nxm-rs/vertex: `crates/swarm/rpc/proto/chunk.proto`, `crates/swarm/rpc/src/{grpc/chunk.rs,adapter.rs}`, `crates/swarm/stream`, `crates/ffi`, `docs/agents/api-surface.md`, `docs/architecture/node-types.md`
- nectar — https://github.com/nxm-rs/nectar: `crates/primitives/src/store`, `crates/postage-issuer`, `crates/postage-usage` (SBU1), `docs/RESTRUCTURE-PLAN.md`
- dipper — https://github.com/nxm-rs/dipper: `src/store.rs`
- envelope POC — https://github.com/acud/envelope, `acud/bee@cli-embedding-poc`
- bee — https://github.com/ethersphere/bee: `pkg/api/pb/chunkstream.proto`, `pkg/api/chunk_stream.go`, `pkg/pushsync`, `pkg/pusher`, `pkg/storer`, `pkg/steward`, `pkg/accesscontrol`
- Bee Diet research — `ethersphere/bee@bee-diet-expetiments`: `bee_diet/research-summary.md`, `bee_diet/endpoint-graph` (`demo_graph/merged.json`), `contracts/` (gRPC seam prototype and benchmarks)
- SWIP PR #94 (`window.swarm` provider API); SWIP PR #67 (strictly typed chunks)

## Copyright

Copyright and related rights waived via [CC0](https://creativecommons.org/publicdomain/zero/1.0/).
