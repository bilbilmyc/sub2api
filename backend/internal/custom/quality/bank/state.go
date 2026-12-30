package bank

import (
	"fmt"
	"slices"
	"strings"
)

func (b builder) queue() triple {
	lanes := []string{"L", "M", "N"}
	groups := b.names(3)
	caps, slots := map[string]int{}, map[string]int{}
	for i, g := range groups {
		caps[g] = b.n(1, 3)
		slots[lanes[i]] = b.n(1, 3)
	}
	limit := b.n(1, 2)
	mode := b.IntN(2)
	type job struct {
		id         int
		group, key string
		prefs      []string
	}
	var jobs []job
	var table []any
	for i, id := range b.Perm(18) {
		g := groups[b.IntN(3)]
		key := fmt.Sprint(g, b.IntN(2))
		var prefs []string
		for _, idx := range b.Perm(3)[:b.n(1, 3)] {
			prefs = append(prefs, lanes[idx])
		}
		jobs = append(jobs, job{id + 101, g, key, prefs})
		table = append(table, []any{i + 1, id + 101, g, key, prefs})
	}
	b.Shuffle(len(table), func(i, j int) { table[i], table[j] = table[j], table[i] })
	version := func(rows []any) (Question, int) {
		count := map[string]int{}
		used := map[string]int{}
		keys := map[string]int{}
		var result []any
		type allocation struct{ group, key, lane string }
		releases := map[int][]allocation{}
		for t, j := range jobs {
			for _, released := range releases[t] {
				count[released.group]--
				keys[released.key]--
				used[released.lane]--
			}
			if count[j.group] >= caps[j.group] || keys[j.key] >= limit {
				continue
			}
			best := ""
			space := 0
			for _, x := range j.prefs {
				if free := slots[x] - used[x]; free > space {
					best = x
					space = free
					if mode == 0 {
						break
					}
				}
			}
			if best != "" {
				count[j.group]++
				keys[j.key]++
				used[best]++
				releases[t+4+j.id%3] = append(releases[t+4+j.id%3], allocation{j.group, j.key, best})
				result = append(result, []any{j.id, best})
			}
		}
		rule := []string{"按偏好顺序取第一个可用通道", "优先剩余名额最多的可用通道，平局按偏好顺序"}[mode]
		p := fmt.Sprintf("视频队列每分钟到达一个任务，到达序号就是分钟数。按到达序号升序扫描，每个任务只看一次，初始无占用。分组上限 %s，每个 Key 上限 %d，通道空位 %s。只能用任务偏好表内还有空位的通道，%s。无法满足就跳过并继续。分配成功立刻占用分组、Key、通道各一名额，任务持续 4 加上任务号除以 3 的余数这么多分钟。若第 t 分钟启动、持续 d 分钟，在第 t+d 分钟调度前释放全部占用。乱序记录为 [到达序号,任务号,分组,Key,通道偏好表]。\n%s\n按分配顺序输出 [[任务号,\"通道\"],…]。", dump(caps), limit, dump(slots), rule, dump(rows))
		return item(p, result), len(result)
	}
	a, n := version(table)
	if n < 7 {
		return triple{}
	}
	for _, g := range groups {
		caps[g]++
		alt, m := version(table)
		caps[g]--
		if m >= 7 && a.Reference != alt.Reference {
			noise, _ := version(reverse(table))
			return triple{a, alt, noise}
		}
	}
	return triple{}
}

func (b builder) ledger() triple {
	type event struct {
		order, rev, minute int
		state              string
		amount, refund     int
	}
	var rows []event
	var orders []int
	cutoff := b.n(50, 74)
	drop := b.IntN(2) == 1
	for _, x := range b.Perm(790)[:4] {
		orders = append(orders, x+200)
		for v := 1; v <= 4; v++ {
			t := b.n(1, 44)
			if v > 2 {
				t = b.n(35, 92)
			}
			rows = append(rows, event{x + 200, v, t, []string{"结算", "结算", "取消", "审核中"}[b.IntN(4)], b.n(26, 80), b.n(0, 17)})
		}
	}
	extra := rows[b.IntN(len(rows))]
	extra.minute++
	if extra.state == "结算" {
		extra.state = "取消"
	} else {
		extra.state = "结算"
	}
	rows = append(rows, extra)
	b.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	version := func(t int, events []event) (Question, int, int) {
		var table, lines []any
		total, paid := 0, 0
		for _, e := range events {
			table = append(table, []any{e.order, e.rev, e.minute, e.state, e.amount, e.refund})
		}
		for _, id := range orders {
			var best event
			for _, e := range events {
				if e.order != id || e.minute > t || drop && e.state == "审核中" {
					continue
				}
				if e.rev > best.rev || e.rev == best.rev && e.minute > best.minute {
					best = e
				}
			}
			net := 0
			if best.state == "结算" {
				net = best.amount - best.refund
				paid++
			}
			total += net
			lines = append(lines, []int{id, best.rev, best.minute, net})
		}
		policy := "选中审核中快照时净额为 0"
		if drop {
			policy = "选择版本前先丢弃审核中的快照"
		}
		p := fmt.Sprintf("重建第 %d 分钟结束时的结算，忽略尚未到达的记录。%s。每行是完整快照，每单选最高版本，同版本取到达分钟最大的一条。取消净额为 0，结算净额为金额减退款。没有候选时后三项填 0。乱序输入 [订单,版本,到达分钟,状态,金额,退款]。\n%s\n按订单 %s 的顺序输出 {\"rows\":[[订单,选中版本,选中到达分钟,净额],…],\"total\":总净额}。", t, policy, dump(table), dump(orders))
		return item(p, map[string]any{"rows": lines, "total": total}), paid, total
	}
	a, n, base := version(cutoff, rows)
	if n < 2 {
		return triple{}
	}
	for _, e := range rows {
		if e.minute <= cutoff {
			continue
		}
		alt, _, total := version(e.minute, rows)
		if total != base {
			noise, _, _ := version(cutoff, append(rows, event{orders[0], 99, e.minute + 3, "结算", 999, 0}))
			return triple{a, alt, noise}
		}
	}
	return triple{}
}

// The selected service must have a live route and a revocation that
// actually changes the chosen version. All other services are independent.
func (b builder) context() triple {
	const cutoff = 62
	type service struct {
		name     string
		policy   [2]string
		routeAt  int
		quota    [2][2]int
		secondAt [2]int
		cancel   int
	}
	var data []service
	var lines []string
	ids := b.Perm(8800)
	for i := range 72 {
		s := service{name: fmt.Sprint("S", 1000+ids[i]), routeAt: b.n(41, 80)}
		if i == 0 {
			s.routeAt = b.n(41, 61)
		}
		for j := range 2 {
			s.policy[j] = fmt.Sprint("P", 10000+b.IntN(40000)*2+j)
			at := s.routeAt
			if j == 0 {
				at = b.n(15, 40)
			}
			lines = append(lines, dump([]any{"路由", s.name, j + 1, s.policy[j], at}))
			s.secondAt[j] = b.n(45, 81)
			if i == 0 && j == 1 {
				s.secondAt[j] = b.n(45, 55)
			}
			for k := range 2 {
				t := s.secondAt[j]
				if k == 0 {
					t = b.n(30, 44)
				}
				s.quota[j][k] = b.n(2, 29)
				if i == 0 && j == 1 && k == 1 && s.quota[j][1] == s.quota[j][0] {
					s.quota[j][1]++
				}
				lines = append(lines, dump([]any{"额度", s.name, s.policy[j], k + 1, s.quota[j][k], t}))
			}
		}
		s.cancel = 99
		if i == 0 {
			s.cancel = b.n(56, 62)
		} else if b.IntN(2) == 0 {
			s.cancel = b.n(52, 74)
		}
		if s.cancel < 99 {
			lines = append(lines, dump([]any{"撤回", s.name, s.policy[1], 2, s.cancel}))
		}
		data = append(data, s)
	}
	targets := []int{0}
	for _, i := range b.Perm(71)[:3] {
		targets = append(targets, i+1)
	}
	b.Shuffle(4, func(i, j int) { targets[i], targets[j] = targets[j], targets[i] })
	b.Shuffle(len(lines), func(i, j int) { lines[i], lines[j] = lines[j], lines[i] })
	version := func(table []string, alt bool) Question {
		var names []string
		var result []any
		total := 0
		for _, idx := range targets {
			s := data[idx]
			names = append(names, s.name)
			route, ver := 0, 0
			if s.routeAt <= cutoff {
				route = 1
			}
			if s.secondAt[route] <= cutoff && (route == 0 || s.cancel > cutoff || idx == 0 && alt) {
				ver = 1
			}
			value := s.quota[route][ver]
			total += value
			result = append(result, []any{s.name, s.policy[route], ver + 1, value})
		}
		p := fmt.Sprintf("在第 62 分钟结束时恢复路由与额度。乱序表只看生效分钟不晚于该时点的记录。行分别为 [路由,服务,路由版本,策略,生效分钟]、[额度,服务,策略,额度版本,并发数,生效分钟]、[撤回,服务,策略,被撤回的额度版本,生效分钟]。按服务取最高生效路由版本，只查该服务对应的策略，排除已撤回版本，再取最高生效额度版本。撤回优先于额度记录。\n按 %s 顺序输出 {\"rows\":[[服务,策略,额度版本,并发数],…],\"sum\":并发数总和}。\n%s", dump(names), strings.Join(table, "\n"))
		return item(p, map[string]any{"rows": result, "sum": total})
	}
	shifted := slices.Clone(lines)
	s := data[0]
	revoke := func(t int) string { return dump([]any{"撤回", s.name, s.policy[1], 2, t}) }
	shifted[slices.Index(lines, revoke(s.cancel))] = revoke(63)
	noise := slices.Clone(lines)
	b.Shuffle(len(noise), func(i, j int) { noise[i], noise[j] = noise[j], noise[i] })
	return triple{version(lines, false), version(shifted, true), version(noise, false)}
}
