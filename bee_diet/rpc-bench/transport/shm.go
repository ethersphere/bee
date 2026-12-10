// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transport

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// Shared memory is one memfd mapped MAP_SHARED in both processes.
// Each channel is two byte rings (one per direction). head and tail are
// monotonic byte counters on separate cache lines. Go's atomic operations
// are sequentially consistent inside one process. Across processes the
// same instructions are correct on amd64 and arm64 Linux, but the Go
// memory model does not describe that case. The race detector does not
// see cross-process races.
//
// Read always copies out of the ring. The other process can change the
// bytes after they have been checked, so a slice into the ring would be
// a time-of-check/time-of-use bug. This layer does not offer zero-copy reads.
//
// shm-spin polls and calls Gosched after 1000 empty checks. It burns a core.
// shm-doorbell waits on an eventfd. Each direction has two eventfds: one
// wakes the reader when data arrives, one wakes the writer when space frees.
// A single eventfd cannot block both ways at once during a full-duplex copy.
// The sleeper sets a flag, rechecks the ring, and only then reads the eventfd,
// so a wakeup published in between is not lost.

const (
	cacheLine    = 64
	sleepSlots   = 4
	ringHdrLines = 3

	sleepParentRead  = 0
	sleepParentWrite = 1
	sleepChildRead   = 2
	sleepChildWrite  = 3

	spinTries = 1000
	bellTries = 100
)

func channelStride(ringSize int) int {
	return sleepSlots*cacheLine + 2*(ringHdrLines*cacheLine+ringSize)
}

func mapSize(channels, ringSize int) int {
	return channels * channelStride(ringSize)
}

type ring struct {
	head   *atomic.Uint64
	tail   *atomic.Uint64
	closed *atomic.Uint64
	data   []byte
	size   uint64
}

func (r *ring) avail() uint64 {
	return r.head.Load() - r.tail.Load()
}

func (r *ring) free() uint64 {
	return r.size - r.avail()
}

func (r *ring) isClosed() bool { return r.closed.Load() != 0 }

func (r *ring) setClosed() { r.closed.Store(1) }

func (r *ring) write(p []byte) int {
	if len(p) == 0 {
		return 0
	}
	head := r.head.Load()
	tail := r.tail.Load()
	free := r.size - (head - tail)
	if free == 0 {
		return 0
	}
	n := len(p)
	if uint64(n) > free {
		n = int(free)
	}
	off := int(head & (r.size - 1))
	first := int(r.size) - off
	if first > n {
		first = n
	}
	copy(r.data[off:off+first], p[:first])
	if n > first {
		copy(r.data[:n-first], p[first:n])
	}
	r.head.Store(head + uint64(n))
	return n
}

func (r *ring) read(p []byte) int {
	if len(p) == 0 {
		return 0
	}
	head := r.head.Load()
	tail := r.tail.Load()
	avail := head - tail
	if avail == 0 {
		return 0
	}
	n := len(p)
	if uint64(n) > avail {
		n = int(avail)
	}
	off := int(tail & (r.size - 1))
	first := int(r.size) - off
	if first > n {
		first = n
	}
	copy(p[:first], r.data[off:off+first])
	if n > first {
		copy(p[first:n], r.data[:n-first])
	}
	r.tail.Store(tail + uint64(n))
	return n
}

type channelMem struct {
	sleep    [sleepSlots]*atomic.Uint64
	toChild  *ring
	toParent *ring
}

func parseMap(mem []byte, channels, ringSize int) []channelMem {
	out := make([]channelMem, channels)
	stride := channelStride(ringSize)
	for i := range out {
		base := mem[i*stride : (i+1)*stride : (i+1)*stride]
		off := 0
		for s := range sleepSlots {
			out[i].sleep[s] = u64at(base, off)
			off += cacheLine
		}
		out[i].toChild = ringAt(base, &off, ringSize)
		out[i].toParent = ringAt(base, &off, ringSize)
	}
	return out
}

func ringAt(mem []byte, off *int, ringSize int) *ring {
	r := &ring{
		head:   u64at(mem, *off),
		tail:   u64at(mem, *off+cacheLine),
		closed: u64at(mem, *off+2*cacheLine),
		size:   uint64(ringSize),
	}
	dataAt := *off + ringHdrLines*cacheLine
	r.data = mem[dataAt : dataAt+ringSize : dataAt+ringSize]
	*off = dataAt + ringSize
	return r
}

func u64at(mem []byte, off int) *atomic.Uint64 {
	return (*atomic.Uint64)(unsafe.Pointer(&mem[off]))
}

// shmConn is one direction pair. Deadlines are no-ops; see duplexConn.
type shmConn struct {
	tx, rx *ring
	// Sleep flags and eventfds this side waits on.
	readSleep  *atomic.Uint64
	writeSleep *atomic.Uint64
	wakeRead   *os.File
	wakeWrite  *os.File
	// Peer flags this side sets off after publishing or freeing space.
	peerReadSleep  *atomic.Uint64
	peerWriteSleep *atomic.Uint64
	pokeRead       *os.File
	pokeWrite      *os.File

	doorbell    bool
	localClosed atomic.Bool
	once        sync.Once
	local       net.Addr
}

func newSHMConn(ch channelMem, child bool, wakeRead, wakeWrite, pokeRead, pokeWrite *os.File, doorbell bool) *shmConn {
	c := &shmConn{
		doorbell:  doorbell,
		wakeRead:  wakeRead,
		wakeWrite: wakeWrite,
		pokeRead:  pokeRead,
		pokeWrite: pokeWrite,
		local:     endpoint{"shm", "parent"},
	}
	if child {
		c.tx = ch.toParent
		c.rx = ch.toChild
		c.readSleep = ch.sleep[sleepChildRead]
		c.writeSleep = ch.sleep[sleepChildWrite]
		c.peerReadSleep = ch.sleep[sleepParentRead]
		c.peerWriteSleep = ch.sleep[sleepParentWrite]
		c.local = endpoint{"shm", "child"}
		return c
	}
	c.tx = ch.toChild
	c.rx = ch.toParent
	c.readSleep = ch.sleep[sleepParentRead]
	c.writeSleep = ch.sleep[sleepParentWrite]
	c.peerReadSleep = ch.sleep[sleepChildRead]
	c.peerWriteSleep = ch.sleep[sleepChildWrite]
	return c
}

func (c *shmConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if c.localClosed.Load() {
			return 0, net.ErrClosed
		}
		n := c.rx.read(p)
		if n > 0 {
			poke(c.peerWriteSleep, c.pokeWrite)
			return n, nil
		}
		if c.rx.isClosed() {
			return 0, io.EOF
		}
		if err := c.wait(func() bool { return c.rx.avail() > 0 || c.rx.isClosed() || c.localClosed.Load() }, c.readSleep, c.wakeRead); err != nil {
			if c.localClosed.Load() || c.rx.isClosed() {
				return 0, io.EOF
			}
			return 0, err
		}
	}
}

func (c *shmConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	written := 0
	for written < len(p) {
		if c.localClosed.Load() {
			if written > 0 {
				return written, net.ErrClosed
			}
			return 0, net.ErrClosed
		}
		if c.tx.isClosed() {
			if written > 0 {
				return written, io.ErrClosedPipe
			}
			return 0, io.ErrClosedPipe
		}
		n := c.tx.write(p[written:])
		if n > 0 {
			written += n
			poke(c.peerReadSleep, c.pokeRead)
			continue
		}
		if err := c.wait(func() bool {
			return c.tx.free() > 0 || c.tx.isClosed() || c.localClosed.Load()
		}, c.writeSleep, c.wakeWrite); err != nil {
			if written > 0 {
				return written, err
			}
			return 0, err
		}
	}
	return written, nil
}

func (c *shmConn) wait(ready func() bool, sleep *atomic.Uint64, bell *os.File) error {
	if !c.doorbell {
		for spins := 0; ; spins++ {
			if ready() {
				return nil
			}
			if spins == spinTries {
				runtime.Gosched()
				spins = 0
			}
		}
	}
	for range bellTries {
		if ready() {
			return nil
		}
	}
	sleep.Store(1)
	if ready() {
		sleep.Store(0)
		return nil
	}
	var buf [8]byte
	_, err := bell.Read(buf[:])
	sleep.Store(0)
	return err
}

func poke(sleep *atomic.Uint64, bell *os.File) {
	if bell == nil || sleep == nil || sleep.Load() == 0 {
		return
	}
	var one [8]byte
	binary.LittleEndian.PutUint64(one[:], 1)
	_, _ = bell.Write(one[:])
}

func (c *shmConn) Close() error {
	c.once.Do(func() {
		c.localClosed.Store(true)
		if c.tx != nil {
			c.tx.setClosed()
		}
		if c.rx != nil {
			c.rx.setClosed()
		}
		poke(c.peerReadSleep, c.pokeRead)
		poke(c.peerWriteSleep, c.pokeWrite)
		// Unblock a local waiter even if it has not published its sleep flag yet.
		// Closing the fd wakes Go's poller.
		if c.wakeRead != nil {
			_ = c.wakeRead.Close()
		}
		if c.wakeWrite != nil {
			_ = c.wakeWrite.Close()
		}
		if c.pokeRead != nil {
			_ = c.pokeRead.Close()
		}
		if c.pokeWrite != nil {
			_ = c.pokeWrite.Close()
		}
	})
	return nil
}

func (c *shmConn) LocalAddr() net.Addr              { return c.local }
func (c *shmConn) RemoteAddr() net.Addr             { return c.local }
func (c *shmConn) SetDeadline(time.Time) error      { return nil }
func (c *shmConn) SetReadDeadline(time.Time) error  { return nil }
func (c *shmConn) SetWriteDeadline(time.Time) error { return nil }
