// Copyright 2025 The go-ethereum Authors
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
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/

package pathdb

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/internal/testrand"
)

func waitIndexing(db *Database) {
	for {
		metadata := loadIndexMetadata(db.diskdb, typeStateHistory)
		if metadata != nil && metadata.Last >= db.tree.bottom().stateID() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func stateAvail(id uint64, env *tester) bool {
	if env.db.config.StateHistory == 0 {
		return true
	}
	dl := env.db.tree.bottom()
	if dl.stateID() <= env.db.config.StateHistory {
		return true
	}
	firstID := dl.stateID() - env.db.config.StateHistory + 1

	return id+1 >= firstID
}

func checkHistoricalState(env *tester, root common.Hash, id uint64, hr *stateHistoryReader) error {
	if !stateAvail(id, env) {
		return nil
	}

	// Short circuit if the historical state is no longer available
	if rawdb.ReadStateID(env.db.diskdb, root) == nil {
		return fmt.Errorf("state not found %d %x", id, root)
	}

	var (
		dl       = env.db.tree.bottom()
		stateID  = rawdb.ReadStateID(env.db.diskdb, root)
		accounts = env.snapAccounts[root]
		storages = env.snapStorages[root]
	)
	for addrHash, accountData := range accounts {
		latest, _ := dl.account(addrHash, 0)
		blob, err := hr.read(newAccountIdentQuery(env.accountPreimage(addrHash), addrHash), *stateID, dl.stateID(), latest)
		if err != nil {
			return err
		}
		if !bytes.Equal(accountData, blob) {
			return fmt.Errorf("wrong account data, expected %x, got %x", accountData, blob)
		}
	}
	for i := 0; i < len(env.roots); i++ {
		if env.roots[i] == root {
			break
		}
		// Find all accounts deleted in the past, ensure the associated data is null
		for addrHash := range env.snapAccounts[env.roots[i]] {
			if _, ok := accounts[addrHash]; !ok {
				latest, _ := dl.account(addrHash, 0)
				blob, err := hr.read(newAccountIdentQuery(env.accountPreimage(addrHash), addrHash), *stateID, dl.stateID(), latest)
				if err != nil {
					return err
				}
				if len(blob) != 0 {
					return fmt.Errorf("wrong account data, expected null, got %x", blob)
				}
			}
		}
	}
	for addrHash, slots := range storages {
		for slotHash, slotData := range slots {
			latest, _ := dl.storage(addrHash, slotHash, 0)
			blob, err := hr.read(newStorageIdentQuery(env.accountPreimage(addrHash), addrHash, env.hashPreimage(slotHash), slotHash), *stateID, dl.stateID(), latest)
			if err != nil {
				return err
			}
			if !bytes.Equal(slotData, blob) {
				return fmt.Errorf("wrong storage data, expected %x, got %x", slotData, blob)
			}
		}
	}
	for i := 0; i < len(env.roots); i++ {
		if env.roots[i] == root {
			break
		}
		// Find all storage slots deleted in the past, ensure the associated data is null
		for addrHash, slots := range env.snapStorages[env.roots[i]] {
			for slotHash := range slots {
				_, ok := storages[addrHash]
				if ok {
					_, ok = storages[addrHash][slotHash]
				}
				if !ok {
					latest, _ := dl.storage(addrHash, slotHash, 0)
					blob, err := hr.read(newStorageIdentQuery(env.accountPreimage(addrHash), addrHash, env.hashPreimage(slotHash), slotHash), *stateID, dl.stateID(), latest)
					if err != nil {
						return err
					}
					if len(blob) != 0 {
						return fmt.Errorf("wrong storage data, expected null, got %x", blob)
					}
				}
			}
		}
	}
	return nil
}

func TestHistoryReader(t *testing.T) {
	testHistoryReader(t, 0)  // with all histories reserved
	testHistoryReader(t, 10) // with latest 10 histories reserved
}

func testHistoryReader(t *testing.T, historyLimit uint64) {
	maxDiffLayers = 4
	defer func() {
		maxDiffLayers = 128
	}()

	//log.SetDefault(log.NewLogger(log.NewTerminalHandlerWithLevel(os.Stderr, log.LevelDebug, true)))
	config := &testerConfig{
		stateHistory: historyLimit,
		layers:       64,
		enableIndex:  true,
	}
	env := newTester(t, config)
	defer env.release()
	waitIndexing(env.db)

	var (
		roots = env.roots
		dl    = env.db.tree.bottom()
		hr    = newStateHistoryReader(env.db.diskdb, env.db.stateFreezer)
	)
	for i, root := range roots {
		if root == dl.rootHash() {
			break
		}
		if err := checkHistoricalState(env, root, uint64(i+1), hr); err != nil {
			t.Fatal(err)
		}
	}

	// Pile up more histories on top, ensuring the historic reader is not affected
	env.extend(4)
	waitIndexing(env.db)

	for i, root := range roots {
		if root == dl.rootHash() {
			break
		}
		if err := checkHistoricalState(env, root, uint64(i+1), hr); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHistoricalStateReader(t *testing.T) {
	maxDiffLayers = 4
	defer func() {
		maxDiffLayers = 128
	}()

	//log.SetDefault(log.NewLogger(log.NewTerminalHandlerWithLevel(os.Stderr, log.LevelDebug, true)))
	config := &testerConfig{
		stateHistory: 0,
		layers:       64,
		enableIndex:  true,
	}
	env := newTester(t, config)
	defer env.release()
	waitIndexing(env.db)

	// non-canonical state
	fakeRoot := testrand.Hash()
	rawdb.WriteStateID(env.db.diskdb, fakeRoot, 10)

	_, err := env.db.HistoricReader(fakeRoot)
	if err == nil {
		t.Fatal("expected error")
	}
	t.Log(err)

	// canonical state
	realRoot := env.roots[9]
	_, err = env.db.HistoricReader(realRoot)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

// TestHistoricalStateReaderReplacedLayer checks that reads of an old state get
// their value when the disk layer is replaced after they picked it.
func TestHistoricalStateReaderReplacedLayer(t *testing.T) {
	maxDiffLayers = 4
	defer func() {
		maxDiffLayers = 128
	}()

	env := newTester(t, &testerConfig{layers: 32, enableIndex: true})
	defer env.release()
	waitIndexing(env.db)

	root := env.roots[9]
	reader, err := env.db.HistoricReader(root)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, want []byte, read func() ([]byte, error)) {
		t.Helper()

		// Holding the layer's lock stops the read right after it picked the
		// layer. Swap in a copy meanwhile, as a new block would.
		old := env.db.tree.bottom()
		old.lock.Lock()

		var (
			got  []byte
			err  error
			done = make(chan struct{})
		)
		go func() {
			defer close(done)
			got, err = read()
		}()
		time.Sleep(50 * time.Millisecond)

		env.db.tree.lock.Lock()
		env.db.tree.base = newDiskLayer(old.root, old.id, old.db, old.nodes, old.states, old.buffer, old.frozen)
		env.db.tree.lock.Unlock()
		old.stale = true
		old.lock.Unlock()

		<-done
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: got %x (error %v), want %x", name, got, err, want)
		}
	}
	for addrHash, storage := range env.snapStorages[root] {
		if len(storage) == 0 {
			continue
		}
		addr := env.accountPreimage(addrHash)
		check("account", env.snapAccounts[root][addrHash], func() ([]byte, error) {
			return reader.AccountRLP(addr)
		})
		for keyHash, want := range storage {
			check("storage", want, func() ([]byte, error) {
				return reader.Storage(addr, env.hashPreimage(keyHash))
			})
			break // one slot is enough
		}
		return
	}
	t.Fatal("no account with storage to read")
}

// TestReadBottom checks that a read is tried again when a new state replaces the
// disk layer, and given up when the layer went stale without a replacement.
func TestReadBottom(t *testing.T) {
	maxDiffLayers = 4
	defer func() {
		maxDiffLayers = 128
	}()

	env := newTester(t, &testerConfig{layers: 8})
	defer env.release()

	// The first read finds its layer just replaced, the second one succeeds.
	var (
		old   = env.db.tree.bottom()
		calls int
	)
	dl, _, err := env.db.tree.readBottom(func(dl *diskLayer) ([]byte, error) {
		if calls++; calls == 1 {
			env.extend(1)
		}
		return dl.account(common.Hash{}, 0)
	})
	if err != nil || calls != 2 || dl == old || dl != env.db.tree.bottom() {
		t.Fatalf("replaced layer: got error %v after %d reads, new layer: %v, want none after 2 on the new layer", err, calls, dl != old)
	}
	// Without a replacement, trying again would never end.
	calls = 0
	env.db.tree.bottom().markStale()
	_, _, err = env.db.tree.readBottom(func(dl *diskLayer) ([]byte, error) {
		calls++
		return dl.account(common.Hash{}, 0)
	})
	if !errors.Is(err, errSnapshotStale) || calls != 1 {
		t.Fatalf("stale layer: got error %v after %d reads, want %v after 1", err, calls, errSnapshotStale)
	}
}
