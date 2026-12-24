package types

import "time"

// CronSpec is one scheduled turn definition loaded from .agents/crons/<id>.yml.
//
// ID is derived from the file name when the file omits it; the loader rejects
// an id that disagrees with the file name so a definition can be found both by
// its key and by its path.
type CronSpec struct {
	ID       string `yaml:"id,omitempty" json:"id,omitempty"`
	Expr     string `yaml:"expr" json:"expr"`
	Timezone string `yaml:"tz,omitempty" json:"tz,omitempty"`
	Prompt   string `yaml:"prompt" json:"prompt"`
	Team     string `yaml:"team,omitempty" json:"team,omitempty"`
	Enabled  *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports whether this cron may run. An omitted field means enabled:
// only an explicit false turns it off.
func (c CronSpec) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// CronLocation resolves a cron's time zone. An empty name means the host's
// local zone; an unknown name falls back to UTC so a caller that skipped
// validation still gets a usable location rather than a panic.
func CronLocation(tz string) *time.Location {
	if tz == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// NextFire computes the first occurrence strictly after the given instant in
// this cron's time zone. The bool is false when the expression can never match
// (for example 30 February).
func (c CronSpec) NextFire(after time.Time) (time.Time, bool) {
	sched, err := ParseCronExpr(c.Expr)
	if err != nil {
		return time.Time{}, false
	}
	loc := CronLocation(c.Timezone)
	return sched.Next(after.In(loc))
}
