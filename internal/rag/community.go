package rag

import (
	"math"
	"sort"
)

type communityEdge struct {
	a, b   int
	weight float64
}

// communityLevel is one level of a hierarchical Louvain partition.
type communityLevel struct {
	Assign []int // original node index -> community index at this level
	Count  int
}

// hierarchicalCommunities runs deterministic Louvain modularity optimization
// repeatedly on an aggregated graph to produce a hierarchy of partitions
// (finest level first). It is a pure function so it can be unit-tested without
// storage or an LLM.
func hierarchicalCommunities(n int, edges []communityEdge, maxLevels int) []communityLevel {
	if n <= 0 {
		return nil
	}
	base := make([]map[int]float64, n)
	for _, e := range edges {
		if e.a < 0 || e.b < 0 || e.a >= n || e.b >= n || e.a == e.b {
			continue
		}
		w := e.weight
		if w <= 0 {
			w = 1
		}
		if base[e.a] == nil {
			base[e.a] = map[int]float64{}
		}
		if base[e.b] == nil {
			base[e.b] = map[int]float64{}
		}
		base[e.a][e.b] += w
		base[e.b][e.a] += w
	}
	if maxLevels < 1 {
		maxLevels = 1
	}
	origToSuper := make([]int, n)
	for i := range origToSuper {
		origToSuper[i] = i
	}
	var levels []communityLevel
	currentN := n
	agg := base
	for level := 0; level < maxLevels; level++ {
		assign, k := louvainPartition(currentN, agg)
		if k <= 0 {
			break
		}
		// If a higher level produces no merge, stop: it would duplicate the
		// previous partition.
		if level > 0 && k == currentN && isIdentityPartition(assign) {
			break
		}
		origAssign := make([]int, n)
		for orig := 0; orig < n; orig++ {
			origAssign[orig] = assign[origToSuper[orig]]
		}
		levels = append(levels, communityLevel{Assign: origAssign, Count: k})
		if k <= 1 {
			break
		}
		if level == 0 && k == currentN && isIdentityPartition(assign) {
			// Graph had no useful merges at the finest level; no point in
			// aggregating an identical singleton graph.
			break
		}
		// Aggregate the graph onto the new community supernodes.
		nextAdj := make([]map[int]float64, k)
		for u := 0; u < currentN; u++ {
			cu := assign[u]
			for v, w := range agg[u] {
				cv := assign[v]
				if cu == cv || w <= 0 {
					continue
				}
				if nextAdj[cu] == nil {
					nextAdj[cu] = map[int]float64{}
				}
				nextAdj[cu][cv] += w
			}
		}
		for orig := 0; orig < n; orig++ {
			origToSuper[orig] = assign[origToSuper[orig]]
		}
		currentN = k
		agg = nextAdj
		if currentN <= 1 {
			break
		}
	}
	return levels
}

func isIdentityPartition(assign []int) bool {
	for i, c := range assign {
		if c != i {
			return false
		}
	}
	return true
}

// louvainPartition runs deterministic Louvain local moving on an undirected
// weighted graph and renumbers communities by first occurrence.
func louvainPartition(n int, adj []map[int]float64) ([]int, int) {
	if n <= 0 {
		return nil, 0
	}
	deg := make([]float64, n)
	total := 0.0
	for i := 0; i < n; i++ {
		for _, w := range adj[i] {
			if w > 0 {
				deg[i] += w
			}
		}
		total += deg[i]
	}
	comm := make([]int, n)
	for i := range comm {
		comm[i] = i
	}
	if total <= 0 {
		return comm, n
	}
	tot := make([]float64, n)
	copy(tot, deg)
	for pass := 0; pass < 50; pass++ {
		moved := false
		for i := 0; i < n; i++ {
			ki := deg[i]
			if ki <= 0 {
				continue
			}
			cur := comm[i]
			tot[cur] -= ki
			weights := map[int]float64{}
			for j, w := range adj[i] {
				if w > 0 {
					weights[comm[j]] += w
				}
			}
			bestComm := cur
			bestGain := weights[cur] - tot[cur]*ki/total
			candidates := make([]int, 0, len(weights))
			for c := range weights {
				candidates = append(candidates, c)
			}
			sort.Ints(candidates)
			for _, c := range candidates {
				if c == cur {
					continue
				}
				gain := weights[c] - tot[c]*ki/total
				if gain > bestGain+1e-12 || (math.Abs(gain-bestGain) <= 1e-12 && c < bestComm) {
					bestGain = gain
					bestComm = c
				}
			}
			comm[i] = bestComm
			tot[bestComm] += ki
			if bestComm != cur {
				moved = true
			}
		}
		if !moved {
			break
		}
	}
	// Deterministic renumbering by first appearance in node order.
	remap := map[int]int{}
	out := make([]int, n)
	next := 0
	for i, c := range comm {
		idx, ok := remap[c]
		if !ok {
			idx = next
			next++
			remap[c] = idx
		}
		out[i] = idx
	}
	return out, next
}
