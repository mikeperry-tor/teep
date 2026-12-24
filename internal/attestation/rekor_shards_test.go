package attestation

import (
	"math"
	"strings"
	"sync"
	"testing"
)

func TestRekorV1ShardPolicy(t *testing.T) {
	id := strings.Repeat("ab", 32)
	for _, bad := range []string{"", strings.Repeat("0", 64), strings.Repeat("x", 64), id + "ff"} {
		if _, err := NewRekorV1ShardMap(bad, []RekorV1Shard{{TreeID: 1}}); err == nil {
			t.Error("invalid log identity accepted")
		}
	}
	for _, list := range [][]RekorV1Shard{
		{{0, nil}}, {{-1, nil}}, {{1, new(int64(0))}}, {{1, new(int64(-1))}},
		{{1, nil}, {2, nil}}, {{1, new(int64(4))}, {1, nil}},
		{{1, new(int64(math.MaxInt64))}, {2, new(int64(1))}},
		{{1, new(int64(math.MaxInt64))}, {2, nil}},
	} {
		if _, err := NewRekorV1ShardMap(id, list); err == nil {
			t.Error("malformed shard list accepted")
		}
	}
}

func TestRekorV1ShardPosition(t *testing.T) {
	const first = "rekor.sigstore.dev - 10"
	const second = "rekor.sigstore.dev - 20"
	id := strings.Repeat("ab", 32)
	size := int64(4)
	list := []RekorV1Shard{{10, &size}, {20, nil}}
	m, err := NewRekorV1ShardMap(id, list)
	if err != nil {
		t.Fatal(err)
	}
	none, err := NewRekorV1ShardMap(id, []RekorV1Shard{})
	if err != nil {
		t.Fatal(err)
	}
	zero, one, four := new(int64(0)), new(int64(1)), new(int64(4))
	if none.CheckPosition(id, first, 1, zero, zero) == nil || (*RekorV1ShardMap)(nil).CheckPosition(id, first, 1, zero, zero) == nil {
		t.Fatal("unconfigured tree authorized")
	}
	for _, tc := range []struct {
		origin        string
		size          int64
		global, local *int64
		valid         bool
	}{
		{first, 1, zero, zero, true}, {first, 4, new(int64(3)), new(int64(3)), true},
		{second, 1, four, zero, true}, {second, 2, new(int64(5)), one, true},
		{first, 1, nil, zero, false}, {first, 1, zero, nil, false},
		{first, 5, four, four, false}, {first, 0, zero, zero, false}, {first, 1, one, one, false},
		{second, 2, zero, zero, false}, {second, 2, four, one, false},
		{second, 2, new(int64(3)), new(int64(-1)), false},
		{second, math.MaxInt64, four, zero, false},
		{second + " ", 1, four, zero, false}, {"other - 20", 1, four, zero, false},
	} {
		if err := m.CheckPosition(id, tc.origin, tc.size, tc.global, tc.local); (err == nil) != tc.valid {
			t.Errorf("tree %s size %d: %v", tc.origin, tc.size, err)
		}
	}
	if m.CheckPosition(strings.Repeat("ba", 32), first, 1, zero, zero) == nil {
		t.Error("different log key accepted")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				if err := m.CheckPosition(id, second, 1, four, zero); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for range 20 {
		size++
		list[1].TreeID++
	}
	wg.Wait()
}
