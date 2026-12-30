package probe

import "context"

// Target is scoped to one request. Its identity and sender never cross the
// persistence or response boundary.
type Target struct {
	Account  int64
	Proxy    int64
	Identity string `json:"-"`
	Send     Send   `json:"-"`
}

type Prepare func(context.Context, int64) (Target, error)
