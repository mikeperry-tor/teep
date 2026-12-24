package integration

import (
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/bundle"

	"github.com/13rac1/teep/internal/attestation"
	"github.com/13rac1/teep/internal/jsonstrict"
)

// This test checks index arithmetic and the pinned library's parsing.
// The observed order is a test input. It cannot authorize a production log.
func TestVeniceRekorV1Positions(t *testing.T) {
	const id = "c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d"
	shards := []attestation.RekorV1Shard{
		{TreeID: 3904496407287907110, FinalSize: new(int64(4163431))},
		{TreeID: 2605736670972794746, FinalSize: new(int64(117740831))},
		{TreeID: 1193050959916656506, FinalSize: new(int64(4225160524))},
		{TreeID: 4550998590437189948},
	}
	m, err := attestation.NewRekorV1ShardMap(id, shards)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := attestation.NewRekorV1ShardMap(id, shards[1:])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"compose-manager-launcher", "compose-manager-otelcol", "compose-manager", "compose-manager-historical", "dstack-ingress", "dstack-verifier", "private-ai-launcher", "gateway-measurements", "gateway-release"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(decemberEvidence + "public/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := jsonstrict.ValidateUniqueFields(raw); err != nil {
				t.Fatal(err)
			}
			var b bundle.Bundle
			if err := b.UnmarshalJSON(raw); err != nil {
				t.Fatal(err)
			}
			entries, err := b.TlogEntries()
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected one transparency entry: %v", err)
			}
			entry := entries[0]
			proof := entry.TransparencyLogEntry().GetInclusionProof()
			origin, _, ok := strings.Cut(proof.GetCheckpoint().GetEnvelope(), "\n")
			if !ok {
				t.Fatal("missing checkpoint origin")
			}
			key := hex.EncodeToString([]byte(entry.LogKeyID()))
			outer, local := entry.LogIndex(), proof.GetLogIndex()
			if err := m.CheckPosition(key, origin, proof.GetTreeSize(), &outer, &local); err != nil {
				t.Fatal(err)
			}
			if wrong.CheckPosition(key, origin, proof.GetTreeSize(), &outer, &local) == nil || m.CheckPosition(key, origin, proof.GetTreeSize(), &outer, &outer) == nil {
				t.Fatal("accepted a missing preceding tree or a copied index")
			}
		})
	}
}
