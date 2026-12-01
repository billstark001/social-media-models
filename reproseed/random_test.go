package reproseed

import (
	"reflect"
	"testing"
)

func TestSeedAndPrivateSourcesAreAuthenticated(t *testing.T) {
	Seed(7, 11)
	before := Snapshot()
	a := Float64()
	b := NormFloat64()
	c := Keys(map[int64]int{1: 1, 2: 1, 3: 1})
	source := NewPCG(Uint64(), Uint64())
	_ = New(source).Float64()
	after := Snapshot()
	if reflect.DeepEqual(before, after) || len(after) != 3 {
		t.Fatal("RNG certificate did not record consumption/private generator")
	}
	Seed(7, 11)
	if a != Float64() || b != NormFloat64() || !reflect.DeepEqual(c, Keys(map[int64]int{3: 1, 1: 1, 2: 1})) {
		t.Fatal("seeded replay differs")
	}
}
