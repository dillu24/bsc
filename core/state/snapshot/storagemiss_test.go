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

package snapshot

import (
	"bytes"
	"errors"
	"testing"

	"github.com/VictoriaMetrics/fastcache"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
)

// storageMissReader is what both layer types offer, so one check covers both.
type storageMissReader interface {
	Storage(accountHash, storageHash common.Hash) ([]byte, error)
	StorageWithMiss(accountHash, storageHash common.Hash) ([]byte, bool, error)
}

// checkStorageMiss reads a slot through StorageWithMiss and fails unless it
// gives want and reports the miss as wantMissed. Storage must give the same
// value, since it's the same read with the flag dropped.
func checkStorageMiss(t *testing.T, name string, layer storageMissReader, account, slot common.Hash, want []byte, wantMissed bool) {
	t.Helper()

	blob, missed, err := layer.StorageWithMiss(account, slot)
	if err != nil {
		t.Fatalf("%s: read failed: %v", name, err)
	}
	if !bytes.Equal(blob, want) {
		t.Fatalf("%s: value %x, want %x", name, blob, want)
	}
	if missed != wantMissed {
		t.Fatalf("%s: missed %v, want %v", name, missed, wantMissed)
	}
	if plain, err := layer.Storage(account, slot); err != nil || !bytes.Equal(plain, want) {
		t.Fatalf("%s: Storage gave %x (err %v), want %x", name, plain, err, want)
	}
}

// TestDiskLayerStorageMiss checks that the disk layer reports a miss on a
// slot's first read, when it goes to the database, and a hit once the clean
// cache holds it, for slots that exist and slots that don't.
func TestDiskLayerStorageMiss(t *testing.T) {
	var (
		account = randomHash()
		slot    = randomHash()
		absent  = randomHash()
		value   = []byte{0x01, 0x02}
		db      = rawdb.NewMemoryDatabase()
	)
	rawdb.WriteStorageSnapshot(db, account, slot, value)
	disk := &diskLayer{diskdb: db, cache: fastcache.New(500 * 1024)}

	// The first read of each slot misses, as the cache starts empty.
	// Storage, called inside the check, then finds it in the cache.
	checkStorageMiss(t, "first read", disk, account, slot, value, true)
	checkStorageMiss(t, "second read", disk, account, slot, value, false)

	// A slot that doesn't exist is cached as empty, so it misses only once too.
	checkStorageMiss(t, "first read of absent slot", disk, account, absent, nil, true)
	checkStorageMiss(t, "second read of absent slot", disk, account, absent, nil, false)
}

// TestDiskLayerStorageMissErrors checks that a read the disk layer can't serve
// fails as Storage does, and never reports a miss.
func TestDiskLayerStorageMissErrors(t *testing.T) {
	account, slot := randomHash(), randomHash()

	stale := emptyLayer()
	stale.stale = true
	if _, missed, err := stale.StorageWithMiss(account, slot); !errors.Is(err, ErrSnapshotStale) || missed {
		t.Fatalf("stale layer: missed %v, err %v, want ErrSnapshotStale and no miss", missed, err)
	}

	// A marker before every key means nothing has been generated yet.
	generating := emptyLayer()
	generating.genMarker = []byte{0x00}
	if _, missed, err := generating.StorageWithMiss(account, slot); !errors.Is(err, ErrNotCoveredYet) || missed {
		t.Fatalf("layer being generated: missed %v, err %v, want ErrNotCoveredYet and no miss", missed, err)
	}
}

// TestDiffLayerStorageMiss checks that a slot held in a diff layer, the top one
// or one below, is never a miss, and that a slot only the disk layer holds
// reports the disk layer's miss, by every path a diff layer can reach it.
func TestDiffLayerStorageMiss(t *testing.T) {
	var (
		account   = randomHash()
		topSlot   = randomHash()
		lowSlot   = randomHash()
		diskSlot  = randomHash()
		topValue  = []byte{0x0a}
		lowValue  = []byte{0x0b}
		diskValue = []byte{0x0c}
		disk      = emptyLayer()
	)
	rawdb.WriteStorageSnapshot(disk.diskdb, account, diskSlot, diskValue)

	low := newDiffLayer(disk, randomHash(), nil, map[common.Hash]map[common.Hash][]byte{
		account: {lowSlot: lowValue},
	})
	top := newDiffLayer(low, randomHash(), nil, map[common.Hash]map[common.Hash][]byte{
		account: {topSlot: topValue},
	})
	checkStorageMiss(t, "slot in top diff layer", top, account, topSlot, topValue, false)
	checkStorageMiss(t, "slot in lower diff layer", top, account, lowSlot, lowValue, false)

	// No diff layer holds the slot, so the bloom filter sends the read straight
	// to the disk layer, where it misses once and then hits the cache.
	checkStorageMiss(t, "disk slot, first read", top, account, diskSlot, diskValue, true)
	checkStorageMiss(t, "disk slot, second read", top, account, diskSlot, diskValue, false)

	// A bloom filter can also say "maybe here" for a slot no diff layer holds.
	// The read then walks the diff layers before reaching the disk layer, and
	// must carry its miss up the same way. The internal walk is called directly,
	// as a real false positive can't be made on purpose.
	otherSlot := randomHash()
	otherValue := []byte{0x0d}
	rawdb.WriteStorageSnapshot(disk.diskdb, account, otherSlot, otherValue)
	for _, want := range []bool{true, false} {
		blob, missed, err := top.storage(account, otherSlot, 0)
		if err != nil || !bytes.Equal(blob, otherValue) || missed != want {
			t.Fatalf("walk to disk layer: value %x, missed %v, err %v; want %x, missed %v", blob, missed, err, otherValue, want)
		}
	}
}
