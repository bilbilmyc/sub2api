// Package bank produces a fresh, self-contained paper. The three questions
// within each family are related and must not count as independent trials.
package bank

import (
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
)

const Version = "v2.1"
const instruction = "\n只返回要求的 JSON，不加代码围栏或说明。"

type Question struct {
	Family    string `json:"family"`
	Variant   int    `json:"variant"`
	Prompt    string `json:"prompt"`
	Reference string `json:"reference"`
	choices   []string
	keys      string
	size      int
}

type triple [3]Question
type builder struct{ *rand.Rand }

func Generate(seed uint64) ([]Question, error) {
	b := builder{rand.New(rand.NewPCG(seed, 1))}
	cases := []struct {
		key  string
		make func() triple
	}{
		{"queue", b.queue}, {"ledger", b.ledger}, {"cache", b.cache}, {"capacity", b.capacity}, {"evidence", b.evidence}, {"context", b.context},
	}
	var out []Question
	for _, family := range cases {
		var t triple
		for range 300 {
			t = family.make()
			if t[0].Prompt != "" {
				break
			}
		}
		if t[0].Prompt == "" {
			return nil, errors.New("could not generate " + family.key)
		}
		for i := range t {
			t[i].Family = family.key
			t[i].Variant = i
			if t[i].Grade(t[i].Reference) != "pass" {
				return nil, errors.New("bad reference")
			}
		}
		if t[0].Grade(t[1].Reference) != "wrong" || t[1].Grade(t[0].Reference) != "wrong" || t[2].Grade(t[0].Reference) != "pass" || t[0].Grade(t[2].Reference) != "pass" {
			return nil, errors.New("invalid variants")
		}
		out = append(out, t[:]...)
	}
	b.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out, nil
}

func dump(x any) string { v, _ := json.Marshal(x); return string(v) }

func item(p string, a any) Question { return Question{Prompt: p + instruction, Reference: dump(a)} }

func (b builder) n(low, high int) int { return low + b.IntN(high-low+1) }

func (b builder) names(n int) []string {
	letters := strings.Split("ABCDEFGHJKLMNPQRTUVWXYZ", "")
	b.Shuffle(len(letters), func(i, j int) { letters[i], letters[j] = letters[j], letters[i] })
	return letters[:n]
}

func reverse[T any](a []T) []T { v := slices.Clone(a); slices.Reverse(v); return v }

func parse(text string) any {
	if !jsontext.Value(text).IsValid() {
		return nil
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	return v
}

// Table columns have fixed types. A wrong number of rows is a content error.
func shape(example, got any, row bool) bool {
	if reflect.TypeOf(example) != reflect.TypeOf(got) {
		return false
	}
	switch x := example.(type) {
	case map[string]any:
		y, ok := got.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if !shape(v, y[k], false) {
				return false
			}
		}
	case []any:
		y, ok := got.([]any)
		if !ok || row && len(y) != len(x) || len(x) == 0 && len(y) != 0 {
			return false
		}
		for i, v := range y {
			col := 0
			if row {
				col = i
			}
			if !shape(x[col], v, true) {
				return false
			}
		}
	case json.Number:
		n, ok := got.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Int64()
		return err == nil
	}
	return true
}

func (q Question) Grade(raw string) string {
	if len(raw) > 8192 {
		return "format"
	}
	want, got := parse(q.Reference), parse(raw)
	if want == nil || !shape(want, got, false) {
		return "format"
	}
	ok := reflect.DeepEqual(want, got)
	switch q.Family {
	case "capacity", "evidence":
		key := "nodes"
		if q.Family == "evidence" {
			key = "possible"
		}
		fields, _ := got.(map[string]any)
		values, _ := fields[key].([]any)
		sorted := make([]string, 0, len(values))
		for _, v := range values {
			name, _ := v.(string)
			sorted = append(sorted, name)
		}
		slices.Sort(sorted)
		fields[key] = sorted
		ok = dump(fields) == dump(want) || slices.Contains(q.choices, dump(fields))
	case "cache":
		fields, _ := got.(map[string]any)
		ops, _ := fields["ops"].([]any)
		victims, _ := fields["victims"].([]any)
		ok = q.replay(ops, victims)
	}
	if ok {
		return "pass"
	}
	return "wrong"
}

// A divergent eviction needs at least size+1 writes and a pin/hit/unpin.
// The generated witness attains the bound. Accept any witness of that length.
func (b builder) cache() triple {
	keys := b.names(5)
	n := b.n(2, 3)
	makeQ := func(size int, k []string) Question {
		ops := []string{}
		for _, id := range k[:size] {
			ops = append(ops, "W"+id)
		}
		ops = append(ops, "P"+k[0], "H"+k[0], "U"+k[0], "W"+k[size])
		q := item(fmt.Sprintf("为缓存构造最短回归用例。两套实现起初都为空，容量 %d，允许键 %s。每步是大写操作码加键。W 仅在无锁时写不存在的键，若已满先淘汰最旧键，再追加到最新端。P 仅在无锁时锁定已存在的键。H 只能访问被锁的键。U 只能解锁当前被锁的键。P 和 U 不改顺序。正确版的 H 把该键移到最新端，缺陷版的 H 不改变顺序。操作在两版都须合法。最后一步首次出现淘汰键不同，仅内部顺序不同不算。输出任意最短用例 {\"ops\":[\"操作码加键\",…],\"victims\":[\"正确版淘汰键\",\"缺陷版淘汰键\"]}。", size, dump(k)), map[string]any{"ops": ops, "victims": []string{k[1], k[0]}})
		q.size = size
		q.keys = strings.Join(k, "")
		return q
	}
	return triple{makeQ(n, keys), makeQ(n+1, keys), makeQ(n, reverse(keys))}
}

func (q Question) replay(ops, victims []any) bool {
	if len(ops) != q.size+4 || len(victims) != 2 {
		return false
	}
	var good, bad, locked string
	for i, op := range ops {
		s, _ := op.(string)
		if len(s) != 2 || !strings.Contains(q.keys, s[1:]) {
			return false
		}
		k := s[1:]
		switch s[0] {
		case 'W':
			if locked != "" || strings.Contains(good, k) {
				return false
			}
			if len(good) == q.size {
				if good[0] != bad[0] {
					return i == len(ops)-1 && good[:1] == victims[0] && bad[:1] == victims[1]
				}
				good = good[1:]
				bad = bad[1:]
			}
			good += k
			bad += k
		case 'P':
			if locked != "" || !strings.Contains(good, k) {
				return false
			}
			locked = k
		case 'H':
			if locked != k {
				return false
			}
			good = strings.Replace(good, k, "", 1) + k
		case 'U':
			if locked != k {
				return false
			}
			locked = ""
		default:
			return false
		}
	}
	return false
}
