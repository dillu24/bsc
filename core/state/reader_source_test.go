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

package state

import (
	"errors"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/internal/testrand"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/triedb"
	"github.com/ethereum/go-ethereum/triedb/pathdb"
)

// fakeFlatState stands in for a snapshot: it serves slots in the flat state's
// encoding, keyed by hashed address and slot, and reports a miss for the slots
// listed in missed. It can also fail every read, like a stale snapshot.
type fakeFlatState struct {
	values map[common.Hash]map[common.Hash][]byte
	missed map[common.Hash]bool
	err    error
}

func newFakeFlatState(addr common.Address, slot, value common.Hash, missed bool) *fakeFlatState {
	blob, _ := rlp.EncodeToBytes(common.TrimLeftZeroes(value[:]))
	slotHash := crypto.Keccak256Hash(slot[:])
	return &fakeFlatState{
		values: map[common.Hash]map[common.Hash][]byte{crypto.Keccak256Hash(addr[:]): {slotHash: blob}},
		missed: map[common.Hash]bool{slotHash: missed},
	}
}

func (f *fakeFlatState) Account(hash common.Hash) (*types.SlimAccount, error) {
	return nil, f.err
}

func (f *fakeFlatState) Storage(accountHash, storageHash common.Hash) ([]byte, error) {
	blob, _, err := f.StorageWithMiss(accountHash, storageHash)
	return blob, err
}

func (f *fakeFlatState) StorageWithMiss(accountHash, storageHash common.Hash) ([]byte, bool, error) {
	if f.err != nil {
		return nil, false, f.err
	}
	return f.values[accountHash][storageHash], f.missed[storageHash], nil
}

// flatStateWithoutMiss hides StorageWithMiss, like flat state that can't tell
// a cache miss.
type flatStateWithoutMiss struct {
	inner *fakeFlatState
}

func (f flatStateWithoutMiss) Account(hash common.Hash) (*types.SlimAccount, error) {
	return f.inner.Account(hash)
}

func (f flatStateWithoutMiss) Storage(accountHash, storageHash common.Hash) ([]byte, error) {
	return f.inner.Storage(accountHash, storageHash)
}

// TestReadStorageWithSource checks that the source a flat reader reports
// reaches the top of the reader stack an eth_call uses (reader, then
// multiStateReader, then flatReader), together with the right value.
func TestReadStorageWithSource(t *testing.T) {
	var (
		addr  = testrand.Address()
		slot  = testrand.Hash()
		value = testrand.Hash()
	)
	// stack builds the reader stack an eth_call gets, over the given readers.
	stack := func(readers ...StateReader) Reader {
		multi, err := newMultiStateReader(readers...)
		if err != nil {
			t.Fatal(err)
		}
		return newReader(nil, multi)
	}
	stale := newFakeFlatState(addr, slot, value, true)
	stale.err = errors.New("stale")

	for _, tt := range []struct {
		name   string
		reader Reader
		want   ReadSource
	}{
		{"cache hit", stack(newFlatReader(newFakeFlatState(addr, slot, value, false))), SourceMemory},
		{"cache miss", stack(newFlatReader(newFakeFlatState(addr, slot, value, true))), SourceDatabase},
		{"flat state that can't tell", stack(newFlatReader(flatStateWithoutMiss{newFakeFlatState(addr, slot, value, true)})), SourceUnknown},
		{"reader that isn't flat state", stack(newSlowStateReader(map[common.Hash]common.Hash{slot: value}, nil, 0)), SourceUnknown},
		// When the first reader fails, the next one answers, with its own source.
		{"first reader fails", stack(newFlatReader(stale), newFlatReader(newFakeFlatState(addr, slot, value, false))), SourceMemory},
	} {
		got, source, err := readStorageWithSource(tt.reader, addr, slot)
		if err != nil {
			t.Fatalf("%s: read failed: %v", tt.name, err)
		}
		if got != value {
			t.Fatalf("%s: value %x, want %x", tt.name, got, value)
		}
		if source != tt.want {
			t.Fatalf("%s: source %v, want %v", tt.name, source, tt.want)
		}
	}

	// When every reader fails, the read fails with no source.
	if _, source, err := readStorageWithSource(stack(newFlatReader(stale)), addr, slot); err == nil || source != SourceUnknown {
		t.Fatalf("all readers fail: source %v, err %v, want an error and %v", source, err, SourceUnknown)
	}
}

// TestStorageReadHookSource checks, on a real snapshot, that the hook hears
// where each read was served: a recent block's change from memory, an older
// slot from the database on its first read, then from the clean cache.
func TestStorageReadHookSource(t *testing.T) {
	var (
		disk     = rawdb.NewMemoryDatabase()
		tdb      = triedb.NewDatabase(disk, nil)
		snaps, _ = snapshot.New(snapshot.Config{CacheSize: 10}, disk, tdb, types.EmptyRootHash, 128, false)
		addr     = testrand.Address()
		slot     = testrand.Hash()
		value    = testrand.Hash()
	)
	sdb, err := New(types.EmptyRootHash, NewMPTDatabase(tdb, nil).WithSnapshot(snaps))
	if err != nil {
		t.Fatal(err)
	}
	// A nonce, so the commit doesn't drop the account as empty.
	sdb.SetNonce(addr, 1, tracing.NonceChangeUnspecified)
	sdb.SetState(addr, slot, value)
	root, err := sdb.Commit(0, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tdb.Commit(root, false); err != nil {
		t.Fatal(err)
	}

	// readSource reads the slot on a fresh state, as an eth_call would, and
	// returns where the hook heard it was found.
	readSource := func(snaps *snapshot.Tree) ReadSource {
		t.Helper()
		state, err := New(root, NewMPTDatabase(tdb, nil).WithSnapshot(snaps))
		if err != nil {
			t.Fatal(err)
		}
		var sources []ReadSource
		state.SetStorageReadHook(func(_ time.Duration, source ReadSource) { sources = append(sources, source) })
		if got := state.GetState(addr, slot); got != value {
			t.Fatalf("value %x, want %x", got, value)
		}
		if len(sources) != 1 {
			t.Fatalf("hook heard %d reads, want 1", len(sources))
		}
		return sources[0]
	}
	// The block that wrote the slot is still a diff layer, held in memory.
	if source := readSource(snaps); source != SourceMemory {
		t.Fatalf("slot in a diff layer: source %v, want %v", source, SourceMemory)
	}

	// Write the diff layer to the database, then load the snapshot again, as
	// after a restart, so its clean cache starts empty.
	if err := snaps.Cap(root, 0); err != nil {
		t.Fatal(err)
	}
	reloaded, err := snapshot.New(snapshot.Config{CacheSize: 10}, disk, tdb, root, 128, false)
	if err != nil {
		t.Fatal(err)
	}
	if source := readSource(reloaded); source != SourceDatabase {
		t.Fatalf("first read after reload: source %v, want %v", source, SourceDatabase)
	}
	if source := readSource(reloaded); source != SourceMemory {
		t.Fatalf("second read after reload: source %v, want %v", source, SourceMemory)
	}
}

// TestStorageReadHookSourcePathScheme is TestStorageReadHookSource on the path
// scheme, whose own flat state serves an eth_call's reads instead of the
// snapshot: a recent block's change from memory, an older slot from the
// database on its first read, then from the clean cache.
func TestStorageReadHookSourcePathScheme(t *testing.T) {
	var (
		disk   = rawdb.NewMemoryDatabase()
		config = &triedb.Config{PathDB: pathdb.Defaults}
		tdb    = triedb.NewDatabase(disk, config)
		addr   = testrand.Address()
		slot   = testrand.Hash()
		value  = testrand.Hash()
	)
	sdb, err := New(types.EmptyRootHash, NewMPTDatabase(tdb, nil))
	if err != nil {
		t.Fatal(err)
	}
	// A nonce, so the commit doesn't drop the account as empty.
	sdb.SetNonce(addr, 1, tracing.NonceChangeUnspecified)
	sdb.SetState(addr, slot, value)
	root, err := sdb.Commit(1, true, false)
	if err != nil {
		t.Fatal(err)
	}

	// readSource reads the slot on a fresh state, as an eth_call would, and
	// returns where the hook heard it was found.
	readSource := func(tdb *triedb.Database) ReadSource {
		t.Helper()
		state, err := New(root, NewMPTDatabase(tdb, nil))
		if err != nil {
			t.Fatal(err)
		}
		var sources []ReadSource
		state.SetStorageReadHook(func(_ time.Duration, source ReadSource) { sources = append(sources, source) })
		if got := state.GetState(addr, slot); got != value {
			t.Fatalf("value %x, want %x", got, value)
		}
		if len(sources) != 1 {
			t.Fatalf("hook heard %d reads, want 1", len(sources))
		}
		return sources[0]
	}
	// The block that wrote the slot is still a diff layer, held in memory.
	if source := readSource(tdb); source != SourceMemory {
		t.Fatalf("slot in a diff layer: source %v, want %v", source, SourceMemory)
	}

	// Write the diff layer to the database, then open it again, as after a
	// restart, so the clean cache starts empty.
	if err := tdb.Commit(root, false); err != nil {
		t.Fatal(err)
	}
	if err := tdb.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := triedb.NewDatabase(disk, config)
	defer reopened.Close()

	if source := readSource(reopened); source != SourceDatabase {
		t.Fatalf("first read after reopening: source %v, want %v", source, SourceDatabase)
	}
	if source := readSource(reopened); source != SourceMemory {
		t.Fatalf("second read after reopening: source %v, want %v", source, SourceMemory)
	}
}
