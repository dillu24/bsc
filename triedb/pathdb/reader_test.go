// Copyright 2026 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package pathdb

import (
	"bytes"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/trie/trienode"
)

// TestReaderStorageWithMiss checks that the state reader reports a miss only
// for slots it had to read from the database: not for a slot a diff layer
// holds, and not for one the clean cache already has.
func TestReaderStorageWithMiss(t *testing.T) {
	var (
		diskdb  = rawdb.NewMemoryDatabase()
		account = common.Hash{0x01}
		onDisk  = common.Hash{0x02}
		inDiff  = common.Hash{0x03}
		absent  = common.Hash{0x04}
		root    = common.Hash{0xaa}
	)
	// A clean cache, so a second read of a slot can come from memory.
	db := New(diskdb, &Config{NoAsyncGeneration: true, StateCleanSize: 1024 * 1024}, false)
	defer db.Close()

	// Written after New, which clears flat state it finds on a fresh database.
	rawdb.WriteStorageSnapshot(diskdb, account, onDisk, []byte{0x0a})

	storages := map[common.Hash]map[common.Hash][]byte{account: {inDiff: {0x0b}}}
	if err := db.Update(root, types.EmptyRootHash, 1, trienode.NewMergedNodeSet(), NewStateSetWithOrigin(nil, storages, nil, nil, false)); err != nil {
		t.Fatal(err)
	}
	sr, err := db.StateReader(root)
	if err != nil {
		t.Fatal(err)
	}
	// The interface core/state looks for to tell memory reads from database ones.
	r, ok := sr.(interface {
		StorageWithMiss(accountHash, storageHash common.Hash) ([]byte, bool, error)
	})
	if !ok {
		t.Fatal("state reader doesn't report cache misses")
	}
	for _, tt := range []struct {
		name   string
		slot   common.Hash
		want   []byte
		missed bool
	}{
		{"slot in a diff layer", inDiff, []byte{0x0b}, false},
		{"slot on disk, first read", onDisk, []byte{0x0a}, true},
		{"slot on disk, second read", onDisk, []byte{0x0a}, false},
		// A slot that doesn't exist is read from the database once too, and
		// then cached as empty.
		{"absent slot, first read", absent, nil, true},
		{"absent slot, second read", absent, nil, false},
	} {
		blob, missed, err := r.StorageWithMiss(account, tt.slot)
		if err != nil {
			t.Fatalf("%s: read failed: %v", tt.name, err)
		}
		if !bytes.Equal(blob, tt.want) {
			t.Fatalf("%s: value %x, want %x", tt.name, blob, tt.want)
		}
		if missed != tt.missed {
			t.Fatalf("%s: missed %v, want %v", tt.name, missed, tt.missed)
		}
	}
}
