package syncstate

import (
	"errors"
	"fmt"
	"sort"
)

// MaxPlanRecords bounds one metadata exchange.
const MaxPlanRecords = 4096

// Plan returns remote winners sorted by name without mutating either input.
// An identical remote version is omitted. Duplicate logical names are invalid.
//
// A malformed record or a duplicate name rejects the whole exchange (nil plan):
// the peer's list is not trustworthy. An equivocating record (same writer and
// version as ours, different content) is left OUT of the plan and reported in
// the returned error (errors.Is(err, ErrEquivocation)) while other names are
// still planned, so one inconsistent file cannot stall synchronisation of the
// rest. Plan performs no network or storage I/O.
func Plan(local, remote []Versioned) ([]Versioned, error) {
	if len(local) > MaxPlanRecords || len(remote) > MaxPlanRecords {
		return nil, fmt.Errorf("%w: more than %d records", ErrInvalidRecord, MaxPlanRecords)
	}
	index := func(list []Versioned, side string) (map[string]Versioned, error) {
		m := make(map[string]Versioned, len(list))
		for _, v := range list {
			if err := v.Validate(); err != nil {
				return nil, fmt.Errorf("%s: %w", side, err)
			}
			if _, dup := m[v.Name]; dup {
				return nil, fmt.Errorf("%w: duplicate %s name %q", ErrInvalidRecord, side, v.Name)
			}
			m[v.Name] = v
		}
		return m, nil
	}
	l, err := index(local, "local")
	if err != nil {
		return nil, err
	}
	r, err := index(remote, "remote")
	if err != nil {
		return nil, err
	}
	var plan []Versioned
	var conflicts []error
	for name, rv := range r {
		lv, ok := l[name]
		if !ok {
			plan = append(plan, rv)
			continue
		}
		c, err := Compare(rv, lv)
		if err != nil {
			conflicts = append(conflicts, err)
			continue
		}
		if c > 0 {
			plan = append(plan, rv)
		}
	}
	sort.Slice(plan, func(i, j int) bool { return plan[i].Name < plan[j].Name })
	if plan == nil {
		plan = []Versioned{}
	}
	return plan, errors.Join(conflicts...)
}
