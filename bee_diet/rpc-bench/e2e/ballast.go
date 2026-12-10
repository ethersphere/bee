// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package e2e

import "unsafe"

// node is one live heap object. The pointer is what the GC has to scan;
// a []byte ballast would not be scanned and would make GC look cheaper
// than it is on a real node.
type node struct {
	next *node
	pad  [48]byte
}

// ballast builds a linked list of about mib mebibytes of pointer nodes.
// The caller must keep the returned pointer reachable until the process exits.
func ballast(mib int) *node {
	if mib <= 0 {
		return nil
	}
	n := int((uint64(mib) << 20) / uint64(unsafe.Sizeof(node{})))
	var head *node
	for range n {
		head = &node{next: head}
	}
	return head
}
