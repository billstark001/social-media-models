// Package reproseed controls the otherwise package-global March 2026 RNG.
// The audit runner calls Seed once and runs one trajectory per process.
package reproseed

import (
	"encoding/hex"
	"fmt"
	std "math/rand/v2"
	"sort"

	"gonum.org/v1/gonum/graph"
)

type Rand = std.Rand
type PCG = std.PCG

var root = std.NewPCG(std.Uint64(), std.Uint64())
var generator = std.New(root)
var enumeration = std.NewPCG(std.Uint64(), std.Uint64())
var enumerationGenerator = std.New(enumeration)
var private []*std.PCG

// Seed resets package-level draws and the independent traversal-order stream.
// This is not the modern simulator's six-stream RNG protocol.
func Seed(seed1, seed2 uint64) {
	root = std.NewPCG(seed1, seed2)
	generator = std.New(root)
	enumeration = std.NewPCG(seed1^0x9e3779b97f4a7c15, seed2^0xd1b54a32d192ed03)
	enumerationGenerator = std.New(enumeration)
	private = nil
}

func Float64() float64                   { return generator.Float64() }
func Uint64() uint64                     { return generator.Uint64() }
func IntN(n int) int                     { return generator.IntN(n) }
func NormFloat64() float64               { return generator.NormFloat64() }
func Shuffle(n int, swap func(int, int)) { generator.Shuffle(n, swap) }
func New(source std.Source) *Rand        { return std.New(source) }

// NewPCG retains the original private Structure generator and exposes its state.
func NewPCG(seed1, seed2 uint64) *PCG {
	source := std.NewPCG(seed1, seed2)
	private = append(private, source)
	return source
}

func Snapshot() map[string]string {
	result := map[string]string{}
	put := func(name string, source *std.PCG) {
		data, err := source.MarshalBinary()
		if err != nil {
			panic(err)
		}
		result[name] = hex.EncodeToString(data)
	}
	put("legacy-global", root)
	put("legacy-enumeration", enumeration)
	for i, source := range private {
		put(fmt.Sprintf("legacy-private-%d", i), source)
	}
	return result
}

// NodeIDs replaces runtime-dependent graph iteration with a seeded permutation.
// Canonical sorting only supplies the permutation's input, not recommendation
// tie priority. Legacy score-only sort comparators remain unchanged.
func NodeIDs(nodes graph.Nodes) []int64 {
	ids := make([]int64, 0, nodes.Len())
	for nodes.Next() {
		ids = append(ids, nodes.Node().ID())
	}
	permute(ids)
	return ids
}

func Keys[T any](values map[int64]T) []int64 {
	ids := make([]int64, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	permute(ids)
	return ids
}

func permute(ids []int64) {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	enumerationGenerator.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
}
