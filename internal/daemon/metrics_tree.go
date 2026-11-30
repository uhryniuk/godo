package daemon

import (
	"github.com/uhryniuk/godo/internal/proto"
)

// Process-tree aggregation (#62): metrics report the whole job TREE,
// not just the leader (npm run dev = npm's RSS while node children do
// the work). Shared pages double-count in RSS sums (htop-tree
// semantics); documented caveat, not a bug.

// descendants returns every pid in the tree rooted at root (inclusive),
// discovered by DFS over the parent map. The root itself is always
// returned even if absent from the map (its own stats may be missing
// while children are visible).
func descendants(parentOf map[int]int, root int) []int {
	children := map[int][]int{}
	for pid, pp := range parentOf {
		children[pp] = append(children[pp], pid)
	}
	out := []int{root}
	seen := map[int]bool{root: true}
	stack := []int{root}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, ch := range children[cur] {
			if !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
				stack = append(stack, ch)
			}
		}
	}
	return out
}

// aggregateTree sums metrics across each tree's pids. Leaders missing
// from sample still emit a zero entry (a sleeping tree reports 0.0 CPU
// rather than vanishing mid-tick).
func aggregateTree(sample map[int]proto.JobMetric, trees map[int][]int) map[int]proto.JobMetric {
	out := map[int]proto.JobMetric{}
	for leader, pids := range trees {
		var cpu float64
		var rss int64
		for _, pid := range pids {
			if m, ok := sample[pid]; ok {
				cpu += m.CPUPercent
				rss += m.RSSKB
			}
		}
		out[leader] = proto.JobMetric{CPUPercent: cpu, RSSKB: rss}
	}
	return out
}
