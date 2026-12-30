package monitor

import (
	"sort"
	"time"
)

type stats struct {
	Rejected int   `json:"rejected"`
	Total    int   `json:"total"`
	OK       int   `json:"ok"`
	First    int   `json:"first"`
	FirstOK  int   `json:"first_ok"`
	Switched int   `json:"switched"`
	Limited  int   `json:"limited"`
	Auth     int   `json:"auth"`
	Server   int   `json:"server"`
	Streak   int   `json:"streak"`
	Live     int   `json:"live"`
	Queued   int   `json:"queued"`
	TTFTP95  int64 `json:"ttft_p95"`
	TTFTMean int64 `json:"ttft_mean"`
	times    []int64
}

type report struct {
	Now      int64            `json:"now"`
	Limited  bool             `json:"limited"`
	Dropped  uint64           `json:"dropped"`
	Summary  stats            `json:"summary"`
	Accounts map[int64]*stats `json:"accounts"`
	Groups   map[int64]*stats `json:"groups"`
	Live     []row            `json:"live"`
	Recent   []row            `json:"recent"`
}

func bucket(set map[int64]*stats, id int64) *stats {
	if set[id] == nil {
		set[id] = &stats{}
	}
	return set[id]
}

func (s *stats) record(ok, first, clean, switched, limited, auth, server bool, ttft int64) {
	s.Total++
	if ok {
		s.OK++
	} else if s.Total-s.Streak == 1 {
		s.Streak++
	} // newest first
	if first {
		s.First++
		if clean {
			s.FirstOK++
		}
	}
	if switched {
		s.Switched++
	}
	if limited {
		s.Limited++
	}
	if auth {
		s.Auth++
	}
	if server {
		s.Server++
	}
	if ttft > 0 && ok {
		s.times = append(s.times, ttft)
	}
}

func (s *stats) finish() {
	if len(s.times) == 0 {
		return
	}
	sort.Slice(s.times, func(i, j int) bool { return s.times[i] < s.times[j] })
	s.TTFTP95 = s.times[(len(s.times)*95-1)/100]
	for _, v := range s.times {
		s.TTFTMean += v
	}
	s.TTFTMean /= int64(len(s.times))
	s.times = nil
}

func (data *sample) report(minutes int, group int64) report {
	r := report{Now: data.at.UnixMilli(), Limited: data.limited, Dropped: data.dropped, Accounts: map[int64]*stats{}, Groups: map[int64]*stats{}, Live: []row{}, Recent: []row{}}
	for _, d := range data.live {
		g := bucket(r.Groups, d.Group)
		if d.Stage == "queued" {
			g.Queued++
		} else {
			g.Live++
		}
		if group != 0 && d.Group != group {
			continue
		}
		r.Live = append(r.Live, d)
		if d.Stage == "queued" {
			r.Summary.Queued++
			continue
		}
		r.Summary.Live++
		if d.Account > 0 {
			bucket(r.Accounts, d.Account).Live++
		}
	}
	cutoff := data.at.Add(-time.Duration(minutes) * time.Minute).UnixMilli()
	for _, d := range data.done {
		if d.End < cutoff {
			break
		}
		if d.Stage == "queue_full" {
			bucket(r.Groups, d.Group).Rejected++
			if group == 0 || group == d.Group {
				r.Summary.Rejected++
			}
			continue
		}
		ok := d.Status >= 200 && d.Status < 300
		switched := d.Switches > 0
		limited, auth, server := false, false, d.Status >= 500
		clean := ok && !switched && !d.Truncated
		for _, a := range d.Attempts {
			if a.Status != 0 {
				clean = false
			}
			limited = limited || a.Status == 429
			auth = auth || a.Status == 401 || a.Status == 403
			server = server || a.Status >= 500
		}
		bucket(r.Groups, d.Group).record(ok, true, clean, switched, limited, auth, server, d.TTFT)
		if group != 0 && group != d.Group {
			continue
		}
		if len(r.Recent) < 100 {
			r.Recent = append(r.Recent, d)
		}
		r.Summary.record(ok, true, clean, switched, limited, auth, server, d.TTFT)
		// One observation per (request, account), even for same-account retries.
		// A successful replacement must not improve the original account's score.
		for i, a := range d.Attempts {
			if a.Account <= 0 {
				continue
			}
			duplicate := false
			for _, prev := range d.Attempts[:i] {
				if prev.Account == a.Account {
					duplicate = true
					break
				}
			}
			if duplicate {
				continue
			}
			final := a.Account == d.Account
			var throttle, denied, bad bool
			for _, ev := range d.Attempts[i:] {
				if ev.Account != a.Account {
					continue
				}
				throttle = throttle || ev.Status == 429
				denied = denied || ev.Status == 401 || ev.Status == 403
				bad = bad || ev.Status >= 500
			}
			var ttft int64
			if final {
				ttft = d.TTFT
				bad = bad || d.Status >= 500
			}
			bucket(r.Accounts, a.Account).record(ok && final, i == 0, clean, !final || i == 0 && switched, throttle, denied, bad, ttft)
		}
	}
	r.Summary.finish()
	for _, v := range r.Groups {
		v.finish()
	}
	for _, v := range r.Accounts {
		v.finish()
	}
	return r
}
