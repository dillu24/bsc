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

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// ReadSource says where a storage read found its value: in memory, or past the
// state cache in the database, which is the only place a read can wait on disk.
type ReadSource int

const (
	// SourceUnknown means the reader can't tell where the value came from.
	// Today that's every reader but the flat state's: the tries, historical
	// state, and flat state that isn't ready to serve the slot.
	SourceUnknown ReadSource = iota

	// SourceMemory means the value was in memory: in a recent block's
	// changes (a diff layer) or in the flat state's clean cache.
	SourceMemory

	// SourceDatabase means the value missed the flat state's clean cache and
	// was read from the database. The database keeps a cache of its own, so the
	// read may still not have touched the disk.
	SourceDatabase
)

// String implements fmt.Stringer, for logs and test failures.
func (s ReadSource) String() string {
	switch s {
	case SourceMemory:
		return "memory"
	case SourceDatabase:
		return "database"
	default:
		return "unknown"
	}
}

// storageMissReader is implemented by flat state that can tell whether a slot
// missed its clean cache: the snapshot's layers in the hash scheme (see
// snapshot.StorageWithMiss) and the path database's reader in the path scheme.
type storageMissReader interface {
	StorageWithMiss(accountHash, storageHash common.Hash) ([]byte, bool, error)
}

// storageSourceReader is implemented by the state readers that can pass on
// where a storage read found its value. It's optional: a reader without it
// gives SourceUnknown, so it never has to be added to StateReader itself.
type storageSourceReader interface {
	storageWithSource(addr common.Address, slot common.Hash) (common.Hash, ReadSource, error)
}

// readStorageWithSource reads a slot from r, and where r found it if r can tell.
func readStorageWithSource(r StateReader, addr common.Address, slot common.Hash) (common.Hash, ReadSource, error) {
	if sr, ok := r.(storageSourceReader); ok {
		return sr.storageWithSource(addr, slot)
	}
	value, err := r.Storage(addr, slot)
	return value, SourceUnknown, err
}

// storageWithSource is Storage that also says where the slot was found. Flat
// state that can't tell gives SourceUnknown.
func (r *flatReader) storageWithSource(addr common.Address, key common.Hash) (common.Hash, ReadSource, error) {
	snap, ok := r.reader.(storageMissReader)
	if !ok {
		value, err := r.Storage(addr, key)
		return value, SourceUnknown, err
	}
	blob, missed, err := snap.StorageWithMiss(crypto.Keccak256Hash(addr[:]), crypto.Keccak256Hash(key[:]))
	if err != nil {
		return common.Hash{}, SourceUnknown, err
	}
	value, err := decodeFlatSlot(blob)
	if err != nil {
		return common.Hash{}, SourceUnknown, err
	}
	if missed {
		return value, SourceDatabase, nil
	}
	return value, SourceMemory, nil
}

// storageWithSource is Storage that also says where the slot was found. Like
// Storage, it asks the readers in order and the first one to answer wins.
func (r *multiStateReader) storageWithSource(addr common.Address, slot common.Hash) (common.Hash, ReadSource, error) {
	var errs []error
	for _, reader := range r.readers {
		value, source, err := readStorageWithSource(reader, addr, slot)
		if err == nil {
			return value, source, nil
		}
		errs = append(errs, err)
	}
	return common.Hash{}, SourceUnknown, errors.Join(errs...)
}

// storageWithSource is Storage that also says where the slot was found, as
// told by the state reader inside.
func (r *reader) storageWithSource(addr common.Address, slot common.Hash) (common.Hash, ReadSource, error) {
	return readStorageWithSource(r.StateReader, addr, slot)
}
