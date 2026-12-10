// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transport

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// Inherited fd layout for shared memory, starting at fd 3:
//
//	0: memfd
//	then, if doorbell, per channel: parentWakeRead, parentWakeWrite, childWakeRead, childWakeWrite
func setupSHM(cfg Config, doorbell bool) ([]*os.File, Config, func(), error) {
	size := mapSize(cfg.Channels, cfg.RingSize)
	memFile, err := createSHMFile(size)
	if err != nil {
		return nil, Config{}, nil, err
	}
	mem, err := unix.Mmap(int(memFile.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = memFile.Close()
		return nil, Config{}, nil, fmt.Errorf("transport: mmap: %w", err)
	}
	channels := parseMap(mem, cfg.Channels, cfg.RingSize)
	extra := []*os.File{memFile}
	conns := make([]net.Conn, cfg.Channels)
	var bells []*os.File
	for i := range cfg.Channels {
		var wakeRead, wakeWrite, pokeRead, pokeWrite *os.File
		if doorbell {
			fds, err := eventfds(4)
			if err != nil {
				_ = unix.Munmap(mem)
				_ = memFile.Close()
				for _, f := range bells {
					_ = f.Close()
				}
				return nil, Config{}, nil, err
			}
			wakeRead, wakeWrite, pokeRead, pokeWrite = fds[0], fds[1], fds[2], fds[3]
			extra = append(extra, fds...)
			bells = append(bells, fds...)
		}
		conns[i] = newSHMConn(channels[i], false, wakeRead, wakeWrite, pokeRead, pokeWrite, doorbell)
	}
	st := &parentState{conns: conns}
	id := putState(st)
	cfg.ParentID = id
	st.cleanup = func() {
		for _, c := range conns {
			_ = c.Close()
		}
		_ = unix.Munmap(mem)
		_ = memFile.Close()
		if name := memFile.Name(); len(name) > 0 && name != "rpcbench" {
			_ = os.Remove(name)
		}
		parents.Delete(id)
	}
	return extra, cfg, st.cleanup, nil
}

func listenSHM(cfg Config, doorbell bool) (net.Listener, error) {
	memFile := os.NewFile(3, "rpcbench")
	size := mapSize(cfg.Channels, cfg.RingSize)
	mem, err := unix.Mmap(int(memFile.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("transport: child mmap: %w", err)
	}
	channels := parseMap(mem, cfg.Channels, cfg.RingSize)
	conns := make([]net.Conn, cfg.Channels)
	fd := 4
	for i := range cfg.Channels {
		var wakeRead, wakeWrite, pokeRead, pokeWrite *os.File
		if doorbell {
			// Parent's files are parentWakeRead, parentWakeWrite, childWakeRead, childWakeWrite.
			// The child waits on the child fds and pokes the parent fds.
			parentWakeRead := os.NewFile(uintptr(fd), "parent-wake-read")
			parentWakeWrite := os.NewFile(uintptr(fd+1), "parent-wake-write")
			childWakeRead := os.NewFile(uintptr(fd+2), "child-wake-read")
			childWakeWrite := os.NewFile(uintptr(fd+3), "child-wake-write")
			fd += 4
			wakeRead = childWakeRead
			wakeWrite = childWakeWrite
			pokeRead = parentWakeRead
			pokeWrite = parentWakeWrite
		}
		conns[i] = newSHMConn(channels[i], true, wakeRead, wakeWrite, pokeRead, pokeWrite, doorbell)
	}
	return newPreload(conns, endpoint{"shm", "child"}), nil
}

func shmPairs(channels, ringSize int, doorbell bool) (client, server []net.Conn, cleanup func(), err error) {
	size := mapSize(channels, ringSize)
	memFile, err := createSHMFile(size)
	if err != nil {
		return nil, nil, nil, err
	}
	mem, err := unix.Mmap(int(memFile.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = memFile.Close()
		return nil, nil, nil, err
	}
	parsed := parseMap(mem, channels, ringSize)
	client = make([]net.Conn, channels)
	server = make([]net.Conn, channels)
	var opened []*os.File
	fail := func(e error) ([]net.Conn, []net.Conn, func(), error) {
		for _, c := range client {
			if c != nil {
				_ = c.Close()
			}
		}
		for _, c := range server {
			if c != nil {
				_ = c.Close()
			}
		}
		for _, f := range opened {
			_ = f.Close()
		}
		_ = unix.Munmap(mem)
		_ = memFile.Close()
		return nil, nil, nil, e
	}
	for i := range channels {
		var pWakeR, pWakeW, cWakeR, cWakeW *os.File
		if doorbell {
			fds, err := eventfds(4)
			if err != nil {
				return fail(err)
			}
			opened = append(opened, fds...)
			// Dup so each conn closes its own descriptor.
			dups := make([]*os.File, 4)
			for j, f := range fds {
				d, err := dupFile(f)
				if err != nil {
					return fail(err)
				}
				dups[j] = d
				opened = append(opened, d)
			}
			pWakeR, pWakeW, cWakeR, cWakeW = fds[0], fds[1], fds[2], fds[3]
			client[i] = newSHMConn(parsed[i], false, pWakeR, pWakeW, cWakeR, cWakeW, true)
			server[i] = newSHMConn(parsed[i], true, dups[2], dups[3], dups[0], dups[1], true)
			continue
		}
		client[i] = newSHMConn(parsed[i], false, nil, nil, nil, nil, false)
		server[i] = newSHMConn(parsed[i], true, nil, nil, nil, nil, false)
	}
	cleanup = func() {
		for _, c := range client {
			_ = c.Close()
		}
		for _, c := range server {
			_ = c.Close()
		}
		_ = unix.Munmap(mem)
		name := memFile.Name()
		_ = memFile.Close()
		if name != "" && name != "rpcbench" {
			_ = os.Remove(name)
		}
	}
	return client, server, cleanup, nil
}

func eventfds(n int) ([]*os.File, error) {
	out := make([]*os.File, 0, n)
	for i := range n {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			for _, f := range out {
				_ = f.Close()
			}
			return nil, fmt.Errorf("transport: eventfd: %w", err)
		}
		out = append(out, os.NewFile(uintptr(fd), fmt.Sprintf("eventfd-%d", i)))
	}
	return out, nil
}

func dupFile(f *os.File) (*os.File, error) {
	fd, err := unix.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}
