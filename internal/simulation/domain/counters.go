package domain

import (
	"math"
	"time"

	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// keptPeriods is how many periods of a limit stay in memory. A clock that goes back at midnight returns to the previous
// day for an hour, so the last one alone is not enough.
const keptPeriods = 2

// counters are the totals by limit, period and subject.
type counters struct {
	periods map[string]map[time.Time]map[string]int64
	size    int
}

func (c *counters) read(charge policyapi.Charge) int64 {
	return c.periods[charge.Key][charge.Period][charge.Subject]
}

func (c *counters) addAll(charges []policyapi.Charge, amount, count int64) {
	for _, charge := range charges {
		value := count
		if charge.Measure == policyapi.MeasureAmount {
			value = amount
		}
		if value != 0 {
			c.add(charge, value)
		}
	}
}

func (c *counters) add(charge policyapi.Charge, value int64) {
	periods := c.periods[charge.Key]
	if periods == nil {
		periods = map[time.Time]map[string]int64{}
		c.periods[charge.Key] = periods
	}
	subjects := periods[charge.Period]
	if subjects == nil {
		if len(periods) >= keptPeriods && !c.dropOldest(periods, charge.Period) {
			return
		}
		subjects = map[string]int64{}
		periods[charge.Period] = subjects
	}
	total, known := subjects[charge.Subject]
	if !known {
		c.size++
	}
	if value > 0 && total > math.MaxInt64-value {
		total, value = math.MaxInt64, 0
	}
	subjects[charge.Subject] = total + value
}

// dropOldest makes room for a period and answers false when it is older than every one kept: it is over, and no decision
// reads it again.
func (c *counters) dropOldest(periods map[time.Time]map[string]int64, added time.Time) bool {
	oldest := added
	for period := range periods {
		if period.Before(oldest) {
			oldest = period
		}
	}
	if oldest.Equal(added) {
		return false
	}
	c.size -= len(periods[oldest])
	delete(periods, oldest)
	return true
}
