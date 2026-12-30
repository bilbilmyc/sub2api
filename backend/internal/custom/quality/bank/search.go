package bank

import (
	"fmt"
	"math/bits"
	"slices"
	"strings"
)

// Count all satisfying orders. Retain only cases where one extra clue
// reduces an ambiguous position to one possible occupant.
func (b builder) evidence() triple {
	const countServices = 7
	names := b.names(countServices)
	pos := b.n(1, 5)
	type clue struct {
		text      string
		x, y, gap int
	}
	var pool []clue
	for i, x := range names {
		for j := i + 1; j < countServices; j++ {
			y := names[j]
			pool = append(pool, clue{x + " 早于 " + y, i, j, 0})
			if j-i == 1 {
				pool = append(pool, clue{x + " 与 " + y + " 相邻", i, j, 1})
			} else {
				pool = append(pool, clue{x + " 与 " + y + " 不相邻", i, j, -1}, clue{fmt.Sprintf("%s 与 %s 之间恰好有 %d 次发布", x, y, j-i-1), i, j, j - i})
			}
		}
	}
	b.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	shown := slices.Clone(names)
	b.Shuffle(countServices, func(i, j int) { shown[i], shown[j] = shown[j], shown[i] })
	solve := func(rules []clue) (Question, int, int) {
		count := 0
		set := map[string]bool{}
		var places [countServices]int
		var walk func(int, int)
		walk = func(i, mask int) {
			if i < countServices {
				for k := range countServices {
					if mask&(1<<k) == 0 {
						places[i] = k
						walk(i+1, mask|1<<k)
					}
				}
				return
			}
			for _, r := range rules {
				d := places[r.y] - places[r.x]
				distance := max(d, -d)
				if r.gap == 0 && d <= 0 || r.gap == -1 && distance == 1 || r.gap > 0 && r.gap != distance {
					return
				}
			}
			count++
			set[names[slices.Index(places[:], pos)]] = true
		}
		walk(0, 0)
		var opts, lines []string
		for name := range set {
			opts = append(opts, name)
		}
		slices.Sort(opts)
		for _, r := range rules {
			lines = append(lines, r.text)
		}
		text := fmt.Sprintf("7 个组件 %s 先后发布，各恰好一次，无并列。下列条件全部为真。\n- %s\n列出所有可能排在第 %d 位的组件，并给出满足全部条件的完整顺序共有多少种。输出 {\"possible\":[\"组件名\",…],\"count\":整数}，组件不重复，顺序不限。", dump(shown), strings.Join(lines, "\n- "), pos+1)
		return item(text, map[string]any{"possible": opts, "count": count}), len(opts), count
	}
	n := b.n(7, 10)
	rules := pool[:n:n]
	a, nopt, count := solve(rules)
	if nopt < 2 || nopt > 4 || count < 6 || count > 40 {
		return triple{}
	}
	for _, cl := range pool[n:] {
		alt, m, _ := solve(append(rules, cl))
		if m == 1 {
			c, _, _ := solve(reverse(rules))
			return triple{a, alt, c}
		}
	}
	return triple{}
}

func (b builder) capacity() triple {
	const nodes = 12
	names := b.names(nodes)
	var data [nodes][3]int
	var lines []any
	for i, x := range names {
		data[i] = [3]int{i % 4, b.n(2, 8), b.n(2, 11)}
		lines = append(lines, []any{x, data[i][0], data[i][1], data[i][2]})
	}
	b.Shuffle(nodes, func(i, j int) { lines[i], lines[j] = lines[j], lines[i] })
	order := b.Perm(nodes)
	conflict := [][]string{{names[order[0]], names[order[1]]}, {names[order[2]], names[order[3]]}}
	solve := func(limit int, table []any) (Question, int) {
		best := 1000
		var choices []string
		for mask := 1; mask < 1<<nodes; mask++ {
			if bits.OnesCount(uint(mask)) > 7 {
				continue
			}
			used := func(i int) bool { return mask&(1<<order[i]) != 0 }
			if used(0) && used(1) || used(2) && used(3) {
				continue
			}
			var z, largest [4]int
			cost := 0
			var ids []string
			for j, d := range data {
				if mask&(1<<j) != 0 {
					z[d[0]] += d[1]
					largest[d[0]] = max(largest[d[0]], d[1])
					cost += d[2]
					ids = append(ids, names[j])
				}
			}
			// Worst remaining node must be calculated after the zone is lost.
			viable := true
			for lost := range z {
				total, worst := 0, 0
				for zone, v := range z {
					if zone != lost {
						total += v
						worst = max(worst, largest[zone])
					}
				}
				if total-worst < limit {
					viable = false
					break
				}
			}
			if cost > best || !viable {
				continue
			}
			if cost < best {
				choices = nil
				best = cost
			}
			slices.Sort(ids)
			choices = append(choices, dump(map[string]any{"cost": cost, "nodes": ids}))
		}
		if len(choices) == 0 {
			return Question{}, best
		}
		p := fmt.Sprintf("部署最多 7 个节点，每个最多选一次。任意一个可用区整体下线、再从其余可用区额外损失任意一个已选节点后，剩余吞吐总和都必须至少为 %d。冲突对 %s 中两个节点不能同时选。表为 [节点,可用区,吞吐,费用]。\n%s\n求故障前所选节点最低总费用和任一最优组合。输出 {\"nodes\":[\"节点\",…],\"cost\":整数}，节点顺序不限。", limit, dump(conflict), dump(table))
		return Question{Prompt: p + instruction, Reference: choices[0], choices: choices}, best
	}
	limit := b.n(9, 14)
	a, cost := solve(limit, lines)
	alt, higher := solve(limit+2, lines)
	if higher == 1000 || cost >= higher {
		return triple{}
	}
	c, _ := solve(limit, reverse(lines))
	return triple{a, alt, c}
}
