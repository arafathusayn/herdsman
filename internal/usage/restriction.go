package usage

import "slices"

// Meet returns the rules that fit exactly what fits both. An account that only one of them
// has as the organisation's was another's for a while, so it is nobody's.
func Meet(a, b Rules) Rules {
	split := func(a, b []string) (both, one []string) {
		for _, name := range a {
			if slices.Contains(b, name) {
				both = append(both, name)
			} else {
				one = append(one, name)
			}
		}
		return both, one
	}
	var out Rules
	out.Endpoints, _ = split(a.Endpoints, b.Endpoints)
	out.Services, _ = split(a.Services, b.Services)
	var left, right []string
	out.Accounts, left = split(a.Accounts, b.Accounts)
	_, right = split(b.Accounts, a.Accounts)
	out.Others = slices.Concat(a.Others, b.Others, left, right)
	slices.Sort(out.Others)
	out.Others = slices.Compact(out.Others)
	return out
}

// Restriction is what a store still has to apply to all that it has. Nothing new may enter
// it before that, or that would be measured by settings of before it. The zero value owes
// nothing.
type Restriction struct {
	rules   *Rules
	retired bool
}

// Add narrows it by other settings. Their order does not matter, and neither do repeats.
func (r *Restriction) Add(rules Rules) {
	if r.rules != nil {
		rules = Meet(*r.rules, rules)
	}
	r.rules = &rules
}

// Retire is for an organisation that was removed, a person who signed out, and another
// one: nothing of before may stay. No settings after it bring anything back. Rules that
// fit nothing are not the same, because the sessions go on under those.
func (r *Restriction) Retire() { r.retired = true }

// Owed says whether there is anything to apply.
func (r Restriction) Owed() bool { return r.retired || r.rules != nil }

// Rules are those that the store has to follow. They fit nothing after Retire.
func (r Restriction) Rules() Rules {
	if r.retired || r.rules == nil {
		return Rules{}
	}
	return *r.rules
}
