// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package node_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/postage"
	testingpostage "github.com/ethersphere/bee/v2/pkg/postage/testing"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
)

// FuzzRPCServicePut fuzzes RPCService.Put, which parses an address, chunk
// data and a serialized stamp from an embedding program, and from the
// network once the SWIP's binding serves it. Put must not panic; a rejected
// put is a *node.ChunkError for the address and pushes nothing; an accepted
// one pushed exactly the chunk it was given, with a stamp signed by the
// batch owner for that address, and its receipt names the address.
func FuzzRPCServicePut(f *testing.F) {
	owner := newTestSigner(f)
	batch := testingpostage.MustNewBatch(testingpostage.WithOwner(ethAddress(f, owner)))
	batches := batchMap{string(batch.ID): batch}
	self := newTestSigner(f)
	nonce := bytes.Repeat([]byte{0x01}, 32)

	cac := testingc.GenerateTestRandomChunk()
	socChunk := testingc.GenerateTestRandomSoChunk(f, testingc.GenerateTestRandomChunk())
	cacStamp := presignedStamp(f, owner, batch, cac.Address(), 0)

	f.Add(cac.Address().Bytes(), cac.Data(), cacStamp)                                                         // valid CAC
	f.Add(socChunk.Address().Bytes(), socChunk.Data(), presignedStamp(f, owner, batch, socChunk.Address(), 0)) // valid SOC
	f.Add(cac.Address().Bytes(), cac.Data(), presignedStamp(f, owner, batch, cac.Address(), 1))                // wrong bucket
	f.Add(cac.Address().Bytes(), cac.Data()[:swarm.SpanSize], cacStamp)                                        // span only
	f.Add(cac.Address().Bytes(), cac.Data()[:swarm.SpanSize-1], cacStamp)                                      // shorter than a span
	f.Add(cac.Address().Bytes(), make([]byte, swarm.SocMaxChunkSize+1), cacStamp)                              // too long
	f.Add(make([]byte, swarm.HashSize), cac.Data(), cacStamp)                                                  // zero address
	f.Add(cac.Address().Bytes()[:swarm.HashSize-1], cac.Data(), cacStamp)                                      // short address
	f.Add(cac.Address().Bytes(), cac.Data(), cacStamp[:postage.StampSize-1])                                   // short stamp
	f.Add(cac.Address().Bytes(), cac.Data(), []byte{})                                                         // no stamp

	f.Fuzz(func(t *testing.T, addrBytes, data, stampBytes []byte) {
		addr := swarm.NewAddress(addrBytes)
		var pushed swarm.Chunk
		svc := node.NewTestRPCService(node.RPCTestDeps{
			Batches: batches,
			Push: func(_ context.Context, ch swarm.Chunk) (storer.DirectUploadResult, error) {
				pushed = ch
				return storer.DirectUploadResult{Stored: true}, nil
			},
			Signer:    self,
			Nonce:     nonce,
			NetworkID: rpcTestNetworkID,
		})

		receipt, err := svc.Put(t.Context(), addr, data, stampBytes)
		if err != nil {
			var chErr *node.ChunkError
			if !errors.As(err, &chErr) || !chErr.Address.Equal(addr) {
				t.Fatalf("got %v, want a *node.ChunkError for %s", err, addr)
			}
			if pushed != nil {
				t.Fatalf("rejected put pushed %s: %v", pushed.Address(), err)
			}
			return
		}

		if pushed == nil || !pushed.Address().Equal(addr) || !bytes.Equal(pushed.Data(), data) {
			t.Fatal("accepted put did not push the chunk it was given")
		}
		signer, err := postage.RecoverBatchOwner(addr, pushed.Stamp())
		if err != nil || !bytes.Equal(signer, batch.Owner) {
			t.Fatalf("accepted stamp signed by %x (%v), want the batch owner", signer, err)
		}
		if receipt == nil || !receipt.Address.Equal(addr) {
			t.Fatalf("receipt %+v, want one for %s", receipt, addr)
		}
	})
}
