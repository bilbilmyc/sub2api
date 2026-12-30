package bank

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPapers(t *testing.T) {
	for seed := range uint64(100) {
		bank, err := Generate(seed)
		require.NoError(t, err)
		require.Len(t, bank, 18)
		seen := map[string]bool{}
		for _, q := range bank {
			require.False(t, seen[q.Prompt])
			seen[q.Prompt] = true
			require.Equal(t, "pass", q.Grade(q.Reference))
			require.Equal(t, "format", q.Grade("null"))
			require.Equal(t, "format", q.Grade(q.Reference+q.Reference))
		}
	}
	a, _ := Generate(35)
	b, _ := Generate(35)
	require.Equal(t, a, b)
}

func TestGrading(t *testing.T) {
	q := Question{Family: "capacity", Reference: `{"cost":14,"nodes":["B","J","Z"]}`, choices: []string{`{"cost":14,"nodes":["B","K","Z"]}`}}
	require.Equal(t, "pass", q.Grade(`{"nodes":["Z","B","K"],"cost":14}`))
	require.Equal(t, "wrong", q.Grade(`{"nodes":["Z","B","K","K"],"cost":14}`))
	for _, v := range []string{`{"cost":0,"cost":14,"nodes":[]}`, `{"cost":true,"nodes":[]}`, `{"cost":14,"nodes":[[]]}`} {
		require.Equal(t, "format", q.Grade(v))
	}
	t3 := builder{rand.New(rand.NewPCG(2, 3))}.cache()
	a := t3[0]
	a.Family = "cache"
	require.Equal(t, "pass", a.Grade(t3[2].Reference))
	require.Equal(t, "wrong", a.Grade(t3[1].Reference))
	require.Equal(t, "wrong", a.Grade(`{"ops":[],"victims":[]}`))
}
