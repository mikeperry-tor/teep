package attestation

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
)

// RekorV1Shard describes one tree in trusted chronological order.
// Only the last tree can still be growing and have no final size.
type RekorV1Shard struct {
	TreeID    int64
	FinalSize *int64
}

type rekorTree struct {
	offset int64
	limit  int64
}

// RekorV1ShardMap relates global SET indexes to local Merkle proof indexes
// for one public Rekor v1 log key. It does not authenticate its source.
type RekorV1ShardMap struct {
	logID [sha256.Size]byte
	trees map[string]rekorTree
}

// NewRekorV1ShardMap requires a policy from the verifier, never the log
// response. The list must start at global index zero. Copy the sizes so
// updating the source cannot change a map already in use.
func NewRekorV1ShardMap(logID string, ordered []RekorV1Shard) (*RekorV1ShardMap, error) {
	m := &RekorV1ShardMap{trees: make(map[string]rekorTree, len(ordered))}
	if len(logID) != 2*sha256.Size {
		return nil, errors.New("invalid Rekor v1 log ID")
	}
	_, err := hex.Decode(m.logID[:], []byte(logID))
	if err != nil || subtle.ConstantTimeCompare(m.logID[:], make([]byte, sha256.Size)) == 1 {
		return nil, errors.New("invalid Rekor v1 log ID")
	}
	var offset int64
	for i, shard := range ordered {
		if shard.TreeID <= 0 {
			return nil, errors.New("invalid Rekor v1 tree ID")
		}
		origin := "rekor.sigstore.dev - " + strconv.FormatInt(shard.TreeID, 10)
		if _, ok := m.trees[origin]; ok {
			return nil, errors.New("duplicate Rekor v1 tree")
		}
		limit := int64(math.MaxInt64) - offset
		if shard.FinalSize == nil {
			if i != len(ordered)-1 || limit == 0 {
				return nil, errors.New("invalid open Rekor v1 tree")
			}
		} else {
			if *shard.FinalSize <= 0 || *shard.FinalSize > limit {
				return nil, errors.New("invalid Rekor v1 final tree size")
			}
			limit = *shard.FinalSize
		}
		m.trees[origin] = rekorTree{offset: offset, limit: limit}
		offset += limit
	}
	return m, nil
}

// CheckPosition checks only the relationship between two authenticated
// positions. The caller must verify the SET, signed checkpoint, tree size,
// root and inclusion proof for the same entry. An earlier checkpoint for
// a closed tree can cover a prefix of its final contents.
func (m *RekorV1ShardMap) CheckPosition(logID, origin string, treeSize int64, global, local *int64) error {
	if m == nil || global == nil || local == nil {
		return errors.New("missing Rekor v1 policy or position")
	}
	if len(logID) != 2*sha256.Size {
		return errors.New("invalid Rekor v1 log ID")
	}
	id, err := hex.DecodeString(logID)
	if err != nil || subtle.ConstantTimeCompare(m.logID[:], id) != 1 {
		return errors.New("unexpected Rekor v1 log ID")
	}
	tree, ok := m.trees[origin]
	if !ok {
		return errors.New("unapproved Rekor v1 checkpoint origin")
	}
	if treeSize <= 0 || treeSize > tree.limit || *local < 0 || *local >= treeSize {
		return errors.New("invalid Rekor v1 proof position")
	}
	if tree.offset+*local != *global {
		return errors.New("inconsistent Rekor v1 log and proof indexes")
	}
	return nil
}
